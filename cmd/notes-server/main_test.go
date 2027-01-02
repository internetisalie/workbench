package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/internetisalie/workbench/demo/notes/supply"
)

const (
	testWaitLimit        = 10 * time.Second
	forcedCloseWait      = 2 * time.Second
	clientRequestTimeout = 30 * time.Second
	wantShutdownBudget   = 5 * time.Second
)

type waitHandle struct {
	delay  time.Duration
	expire func()
}

type fakeTimeout struct {
	waits   chan waitHandle
	mu      sync.Mutex
	pending []func()
	closed  bool
}

func newFakeTimeout() *fakeTimeout {
	return &fakeTimeout{waits: make(chan waitHandle, 8)}
}

func (f *fakeTimeout) timeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	child, cancel := context.WithCancelCause(parent)
	expire := func() { cancel(context.DeadlineExceeded) }
	f.mu.Lock()
	closed := f.closed
	if !closed {
		f.pending = append(f.pending, expire)
	}
	f.mu.Unlock()
	if closed {
		expire()
		return child, func() { cancel(context.Canceled) }
	}
	f.waits <- waitHandle{delay: d, expire: expire}
	return child, func() { cancel(context.Canceled) }
}

func (f *fakeTimeout) expireAll() {
	f.mu.Lock()
	f.closed = true
	pending := f.pending
	f.pending = nil
	f.mu.Unlock()
	for _, expire := range pending {
		expire()
	}
}

type orderRecorder struct {
	mu     sync.Mutex
	events []string
}

func (r *orderRecorder) add(event string) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

func (r *orderRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

type countingHost struct {
	inner  *supply.Host
	closes atomic.Int32
	closed chan struct{}
	once   sync.Once
	order  *orderRecorder
}

func (h *countingHost) Close(ctx context.Context) error {
	if h.order != nil {
		h.order.add("host-close")
	}
	h.closes.Add(1)
	err := h.inner.Close(ctx)
	h.once.Do(func() { close(h.closed) })
	return err
}

type stubServer struct {
	serveErr    error
	shutdownErr error
	closeErr    error
	shutdownHit chan struct{}
	closeCount  atomic.Int32
}

func (s *stubServer) Serve(net.Listener) error { return s.serveErr }

func (s *stubServer) Shutdown(context.Context) error {
	if s.shutdownHit != nil {
		close(s.shutdownHit)
	}
	return s.shutdownErr
}

func (s *stubServer) Close() error {
	s.closeCount.Add(1)
	return s.closeErr
}

type noopListener struct{}

func (noopListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (noopListener) Close() error              { return nil }
func (noopListener) Addr() net.Addr            { return &net.TCPAddr{} }

func startTestHost(t *testing.T) *countingHost {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.notes")
	inner, err := supply.Start(t.Context(), serverHostName, nil, supply.InFile(serverInstance, path, serverNote))
	if err != nil {
		t.Fatalf("start host: %v", err)
	}
	wrapped := &countingHost{inner: inner, closed: make(chan struct{})}
	t.Cleanup(func() { _ = inner.Close(context.Background()) })
	return wrapped
}

// loom:tc LDT-065-REQ#TC-26
func TestServeUnexpectedReturnCancelsAndJoinsWaiter(t *testing.T) {
	boom := errors.New("accept failed")
	tests := []struct {
		name     string
		serveErr error
		wantErr  error
	}{
		{name: "unexpected serve error", serveErr: boom, wantErr: boom},
		{name: "unrequested ErrServerClosed", serveErr: http.ErrServerClosed, wantErr: http.ErrServerClosed},
		{name: "unexpected nil return", serveErr: nil, wantErr: errUnexpectedServeExit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runUnexpectedServeCase(t, tt.serveErr, tt.wantErr)
		})
	}
}

func runUnexpectedServeCase(t *testing.T, serveErr, wantErr error) {
	t.Helper()
	host := startTestHost(t)
	stub := &stubServer{serveErr: serveErr, shutdownHit: make(chan struct{})}
	err := runWithHost(t.Context(), host, func() (serveOptions, error) {
		return serveOptions{
			listener: noopListener{},
			handler:  http.NewServeMux(),
			timeout:  context.WithTimeout,
			newServer: func(context.Context, http.Handler) httpServer {
				return stub
			},
		}, nil
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("runWithHost() = %v, want %v", err, wantErr)
	}
	assertClosedChannel(t, stub.shutdownHit, "shutdown waiter did not run")
	if got := host.closes.Load(); got != 1 {
		t.Fatalf("host.Close calls = %d, want 1", got)
	}
}

// loom:tc LDT-065-REQ#TC-26
func TestServeHeldHandlerTimeoutForcesCloseAndDrainsBeforeHostClose(t *testing.T) {
	args := setupHeldServerTest(t)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	exerciseHeldShutdown(t, &wg, args)
	wantOrder := []string{"handler-exit", "host-close"}
	if got := args.order.snapshot(); !slices.Equal(got, wantOrder) {
		t.Fatalf("release order = %v, want %v", got, wantOrder)
	}
}

func setupHeldServerTest(t *testing.T) heldServerArgs {
	t.Helper()
	order := &orderRecorder{}
	host := startTestHost(t)
	host.order = order
	return heldServerArgs{
		host:     host,
		listener: listenLocal(t),
		clock:    newFakeTimeout(),
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
		order:    order,
	}
}

func exerciseHeldShutdown(t *testing.T, wg *sync.WaitGroup, args heldServerArgs) {
	t.Helper()
	t.Cleanup(args.clock.expireAll)
	release := closeOnceChan(t, args.release)
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	runDone := startHeldServerRun(runCtx, wg, args)
	clientDone := startHeldHTTPRequest(t, wg, args.listener.Addr().String())
	awaitHeldEntry(t, heldEntryChannels{entered: args.entered, runDone: runDone, clientDone: clientDone})
	cancelRun()
	expireShutdownWait(t, args.clock)
	assertClientInterrupted(t, clientDone)
	assertProviderStillLive(t, args.host)
	release()
	assertHeldRunResult(t, runDone, args.host)
}

func closeOnceChan(t *testing.T, ch chan struct{}) func() {
	t.Helper()
	var once sync.Once
	fn := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(fn)
	return fn
}

type heldServerArgs struct {
	host     *countingHost
	listener net.Listener
	clock    *fakeTimeout
	entered  chan struct{}
	release  chan struct{}
	order    *orderRecorder
}

type runOutcome struct {
	err      error
	panicVal any
}

func startHeldServerRun(ctx context.Context, wg *sync.WaitGroup, args heldServerArgs) <-chan runOutcome {
	done := make(chan runOutcome, 1)
	wg.Go(func() {
		defer recoverRunOutcome(done)
		err := runWithHost(ctx, args.host, func() (serveOptions, error) {
			notesHandler := supply.Handler(supply.Of(args.host.inner, serverInstance))
			return serveOptions{
				listener:  args.listener,
				handler:   gateHandler(notesHandler, args),
				timeout:   args.clock.timeout,
				newServer: defaultHTTPServer,
			}, nil
		})
		done <- runOutcome{err: err}
	})
	return done
}

func gateHandler(next http.Handler, args heldServerArgs) http.Handler {
	var enterOnce sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if args.order != nil {
				args.order.add("handler-exit")
			}
		}()
		enterOnce.Do(func() { close(args.entered) })
		<-args.release
		next.ServeHTTP(w, r)
	})
}

type heldEntryChannels struct {
	entered    <-chan struct{}
	runDone    <-chan runOutcome
	clientDone <-chan runOutcome
}

func awaitHeldEntry(t *testing.T, ch heldEntryChannels) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testWaitLimit)
	defer cancel()
	select {
	case <-ch.entered:
	case out := <-ch.runDone:
		t.Fatalf("held server exited before handler entered: err=%v panic=%v", out.err, out.panicVal)
	case out := <-ch.clientDone:
		t.Fatalf("held client exited before handler entered: err=%v panic=%v", out.err, out.panicVal)
	case <-waitCtx.Done():
		t.Fatal("handler did not enter")
	}
}

func startHeldHTTPRequest(t *testing.T, wg *sync.WaitGroup, addr string) <-chan runOutcome {
	t.Helper()
	reqCtx, cancelReq := context.WithTimeout(t.Context(), clientRequestTimeout)
	t.Cleanup(cancelReq)
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	done := make(chan runOutcome, 1)
	wg.Go(func() {
		defer recoverRunOutcome(done)
		done <- runOutcome{err: doHeldHTTPRequest(reqCtx, transport, addr)}
	})
	return done
}

func doHeldHTTPRequest(ctx context.Context, transport *http.Transport, addr string) error {
	client := &http.Client{Transport: transport}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/notes", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, readErr := io.ReadAll(resp.Body)
	return errors.Join(readErr, resp.Body.Close())
}

func recoverRunOutcome(out chan<- runOutcome) {
	if v := recover(); v != nil {
		out <- runOutcome{panicVal: v}
	}
}

func readRunOutcome(t *testing.T, ch <-chan runOutcome, timeoutMsg string) error {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testWaitLimit)
	defer cancel()
	select {
	case out := <-ch:
		if out.panicVal != nil {
			t.Fatalf("async goroutine panicked: %v", out.panicVal)
		}
		return out.err
	case <-waitCtx.Done():
		t.Fatal(timeoutMsg)
		return nil
	}
}

func expireShutdownWait(t *testing.T, clock *fakeTimeout) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testWaitLimit)
	defer cancel()
	select {
	case w := <-clock.waits:
		if w.delay != wantShutdownBudget {
			t.Fatalf("shutdown delay = %v, want %v", w.delay, wantShutdownBudget)
		}
		w.expire()
	case <-waitCtx.Done():
		t.Fatal("timed out waiting for shutdown timeout registration")
	}
}

func assertClientInterrupted(t *testing.T, clientDone <-chan runOutcome) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), forcedCloseWait)
	defer cancel()
	select {
	case out := <-clientDone:
		assertForcedCloseError(t, out)
	case <-waitCtx.Done():
		t.Fatal("client connection was not forced closed on shutdown timeout")
	}
}

func assertForcedCloseError(t *testing.T, out runOutcome) {
	t.Helper()
	if out.panicVal != nil {
		t.Fatalf("client request panicked: %v", out.panicVal)
	}
	if out.err == nil {
		t.Fatal("held client request succeeded; expected forced connection close")
	}
	var netErr net.Error
	if errors.Is(out.err, context.DeadlineExceeded) || errors.Is(out.err, context.Canceled) || (errors.As(out.err, &netErr) && netErr.Timeout()) {
		t.Fatalf("held client failed with timeout/cancel (%v) instead of forced connection close", out.err)
	}
}

func assertProviderStillLive(t *testing.T, host *countingHost) {
	t.Helper()
	if got := host.closes.Load(); got != 0 {
		t.Fatalf("host.Close ran %d times while handler remained active", got)
	}
	list, err := supply.Of(host.inner, serverInstance).List(t.Context())
	if err != nil || list.At != 0 || len(list.Notes) != 0 {
		t.Fatalf("provider list while handler active = (%+v, %v), want empty at 0", list, err)
	}
}

func assertHeldRunResult(t *testing.T, runDone <-chan runOutcome, host *countingHost) {
	t.Helper()
	err := readRunOutcome(t, runDone, "timed out waiting for server run to exit after handler release")
	if !errors.Is(err, errServerShutdownLimit) {
		t.Fatalf("runWithHost() = %v, want %v", err, errServerShutdownLimit)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runWithHost() wrapped context.DeadlineExceeded: %v", err)
	}
	if got := host.closes.Load(); got != 1 {
		t.Fatalf("host.Close calls = %d, want 1", got)
	}
}

func listenLocal(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func assertClosedChannel(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal(msg)
	}
}

type cutoffServer struct {
	serveFn    func(net.Listener) error
	shutdownFn func(context.Context) error
	closeFn    func() error
}

func (s *cutoffServer) Serve(l net.Listener) error { return s.serveFn(l) }

func (s *cutoffServer) Shutdown(ctx context.Context) error {
	if s.shutdownFn != nil {
		return s.shutdownFn(ctx)
	}
	return nil
}

func (s *cutoffServer) Close() error {
	if s.closeFn != nil {
		return s.closeFn()
	}
	return nil
}

// loom:tc LDT-065-REQ#TC-26
func TestServeAdmissionCutoffBlocksLateDispatchAndDrainsAdmitted(t *testing.T) {
	t.Run("late dispatch after shutdown cutoff rejected before provider", testLateDispatchAfterCutoffRejected)
	t.Run("shutdown timeout closes admission before Server.Close", testShutdownTimeoutClosesAdmissionBeforeClose)
	t.Run("admitted handler before cutoff drains before host close", testAdmittedBeforeCutoffDrainsBeforeHostClose)
}

type cutoffProbe struct {
	nextCalls   atomic.Int32
	codeAtClose atomic.Int32
	captured    http.Handler
}

func testLateDispatchAfterCutoffRejected(t *testing.T) {
	host := startTestHost(t)
	probe := &cutoffProbe{}
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	err := runWithHost(runCtx, host, func() (serveOptions, error) {
		return serveOptions{
			listener: noopListener{},
			handler:  http.HandlerFunc(func(http.ResponseWriter, *http.Request) { probe.nextCalls.Add(1) }),
			timeout:  context.WithTimeout,
			newServer: func(_ context.Context, h http.Handler) httpServer {
				probe.captured = h
				return &cutoffServer{serveFn: func(net.Listener) error { cancelRun(); return http.ErrServerClosed }}
			},
		}, nil
	})
	if err != nil {
		t.Fatalf("runWithHost() = %v, want nil", err)
	}
	assertLateDispatchRejected(t, probe.captured, &probe.nextCalls)
}

func testShutdownTimeoutClosesAdmissionBeforeClose(t *testing.T) {
	host := startTestHost(t)
	probe := &cutoffProbe{}
	clock := newFakeTimeout()
	t.Cleanup(clock.expireAll)
	err := runCutoffTimeoutCase(t, cutoffTimeoutCase{host: host, probe: probe, clock: clock})
	if !errors.Is(err, errServerShutdownLimit) || probe.codeAtClose.Load() != http.StatusServiceUnavailable || probe.nextCalls.Load() != 0 {
		t.Fatalf("err=%v code=%d nextCalls=%d; want shutdown limit, 503, 0", err, probe.codeAtClose.Load(), probe.nextCalls.Load())
	}
}

type cutoffTimeoutCase struct {
	host  *countingHost
	probe *cutoffProbe
	clock *fakeTimeout
}

func runCutoffTimeoutCase(t *testing.T, tc cutoffTimeoutCase) error {
	t.Helper()
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(tc.clock.expireAll)
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	runDone := startCutoffTimeoutRun(runCtx, cancelRun, &wg, tc)
	expireShutdownWait(t, tc.clock)
	return readRunOutcome(t, runDone, "cutoff timeout server run did not exit")
}

func startCutoffTimeoutRun(runCtx context.Context, cancelRun context.CancelFunc, wg *sync.WaitGroup, tc cutoffTimeoutCase) <-chan runOutcome {
	done := make(chan runOutcome, 1)
	wg.Go(func() {
		defer recoverRunOutcome(done)
		done <- runOutcome{err: runCutoffTimeoutServer(runCtx, cancelRun, tc)}
	})
	return done
}

func runCutoffTimeoutServer(runCtx context.Context, cancelRun context.CancelFunc, tc cutoffTimeoutCase) error {
	srv := &cutoffServer{
		serveFn: func(net.Listener) error { cancelRun(); return http.ErrServerClosed },
		shutdownFn: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
		closeFn: func() error {
			tc.probe.codeAtClose.Store(int32(dispatchSyntheticRequest(tc.probe.captured)))
			return nil
		},
	}
	return runWithHost(runCtx, tc.host, func() (serveOptions, error) {
		return serveOptions{
			listener:  noopListener{},
			handler:   http.HandlerFunc(func(http.ResponseWriter, *http.Request) { tc.probe.nextCalls.Add(1) }),
			timeout:   tc.clock.timeout,
			newServer: func(_ context.Context, h http.Handler) httpServer { tc.probe.captured = h; return srv },
		}, nil
	})
}

type recordingHost struct {
	closes atomic.Int32
	order  *orderRecorder
}

func (h *recordingHost) Close(context.Context) error {
	if h.order != nil {
		h.order.add("host-close")
	}
	h.closes.Add(1)
	return nil
}

func testAdmittedBeforeCutoffDrainsBeforeHostClose(t *testing.T) {
	synctest.Test(t, runAdmittedDrainInBubble)
}

func runAdmittedDrainInBubble(t *testing.T) {
	tc := setupAdmittedDrainCase()
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	release := closeOnceChan(t, tc.release)
	runDone := startEarlyReturnWithAdmittedHandler(t, &wg, tc)
	awaitAdmittedEntry(t, tc, runDone)
	synctest.Wait()
	if got := tc.host.closes.Load(); got != 0 {
		t.Fatalf("host.Close ran %d times while admitted handler remained active", got)
	}
	release()
	assertAdmittedDrainSettled(t, runDone, tc)
}

func awaitAdmittedEntry(t *testing.T, tc admittedDrainCase, runDone <-chan runOutcome) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testWaitLimit)
	defer cancel()
	select {
	case <-tc.entered:
	case <-tc.reqExited:
		if err := readRunOutcome(t, tc.reqDone, "synthetic request exited without outcome"); err != nil {
			t.Fatalf("admitted handler exited before entering: %v", err)
		}
		t.Fatal("admitted handler exited without entering")
	case out := <-runDone:
		t.Fatalf("server exited before admitted handler entered: err=%v panic=%v", out.err, out.panicVal)
	case <-waitCtx.Done():
		t.Fatal("admitted handler did not enter")
	}
}

func assertAdmittedDrainSettled(t *testing.T, runDone <-chan runOutcome, tc admittedDrainCase) {
	t.Helper()
	if err := readRunOutcome(t, runDone, "server run did not finish after handler release"); err != nil {
		t.Fatalf("runWithHost() = %v, want nil", err)
	}
	if err := readRunOutcome(t, tc.reqDone, "admitted synthetic request did not finish"); err != nil {
		t.Fatalf("admitted synthetic request err = %v, want nil", err)
	}
	wantOrder := []string{"handler-exit", "host-close"}
	if got := tc.order.snapshot(); !slices.Equal(got, wantOrder) {
		t.Fatalf("release order = %v, want %v", got, wantOrder)
	}
}

type admittedDrainCase struct {
	host      *recordingHost
	order     *orderRecorder
	entered   chan struct{}
	release   chan struct{}
	reqExited chan struct{}
	reqDone   chan runOutcome
}

func setupAdmittedDrainCase() admittedDrainCase {
	order := &orderRecorder{}
	return admittedDrainCase{
		host:      &recordingHost{order: order},
		order:     order,
		entered:   make(chan struct{}),
		release:   make(chan struct{}),
		reqExited: make(chan struct{}),
		reqDone:   make(chan runOutcome, 1),
	}
}

func startEarlyReturnWithAdmittedHandler(t *testing.T, wg *sync.WaitGroup, tc admittedDrainCase) <-chan runOutcome {
	t.Helper()
	runCtx, cancelRun := context.WithCancel(t.Context())
	t.Cleanup(cancelRun)
	done := make(chan runOutcome, 1)
	wg.Go(func() {
		defer recoverRunOutcome(done)
		done <- runOutcome{err: runEarlyAdmittedServer(runCtx, cancelRun, wg, tc)}
	})
	return done
}

func runEarlyAdmittedServer(runCtx context.Context, cancelRun context.CancelFunc, wg *sync.WaitGroup, tc admittedDrainCase) error {
	return runWithHost(runCtx, tc.host, func() (serveOptions, error) {
		return serveOptions{
			listener: noopListener{},
			handler:  makeAdmittedHandler(tc),
			timeout:  context.WithTimeout,
			newServer: func(_ context.Context, h http.Handler) httpServer {
				return makeEarlyCutoffServer(runCtx, cancelRun, wg, earlyCutoffArgs{handler: h, tc: tc})
			},
		}, nil
	})
}

func makeAdmittedHandler(tc admittedDrainCase) http.Handler {
	var enterOnce sync.Once
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		defer tc.order.add("handler-exit")
		enterOnce.Do(func() { close(tc.entered) })
		<-tc.release
	})
}

type earlyCutoffArgs struct {
	handler http.Handler
	tc      admittedDrainCase
}

func makeEarlyCutoffServer(runCtx context.Context, cancelRun context.CancelFunc, wg *sync.WaitGroup, args earlyCutoffArgs) httpServer {
	return &cutoffServer{
		serveFn: func(net.Listener) error {
			startSyntheticRequest(wg, args.handler, args.tc)
			awaitSyntheticEntryOrExit(runCtx, args.tc)
			cancelRun()
			return http.ErrServerClosed
		},
	}
}

func startSyntheticRequest(wg *sync.WaitGroup, h http.Handler, tc admittedDrainCase) {
	wg.Go(func() {
		defer close(tc.reqExited)
		defer recoverRunOutcome(tc.reqDone)
		code := dispatchSyntheticRequest(h)
		if code != http.StatusOK {
			tc.reqDone <- runOutcome{err: fmt.Errorf("admitted synthetic request status = %d, want %d", code, http.StatusOK)}
			return
		}
		tc.reqDone <- runOutcome{}
	})
}

func awaitSyntheticEntryOrExit(runCtx context.Context, tc admittedDrainCase) {
	select {
	case <-tc.entered:
	case <-tc.reqExited:
	case <-runCtx.Done():
	}
}

func assertLateDispatchRejected(t *testing.T, h http.Handler, nextCalls *atomic.Int32) {
	t.Helper()
	if code := dispatchSyntheticRequest(h); code != http.StatusServiceUnavailable {
		t.Fatalf("late dispatch status = %d, want %d", code, http.StatusServiceUnavailable)
	}
	if got := nextCalls.Load(); got != 0 {
		t.Fatalf("provider handler entered %d times after cutoff, want 0", got)
	}
}

func dispatchSyntheticRequest(h http.Handler) int {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/notes", nil)
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestServeRejectsNilComponents(t *testing.T) {
	host := startTestHost(t)
	validOpts := serveOptions{
		listener:  noopListener{},
		handler:   http.NewServeMux(),
		timeout:   context.WithTimeout,
		newServer: defaultHTTPServer,
	}
	t.Run("runWithHost", func(t *testing.T) { assertRunWithHostNilCases(t, host, validOpts) })
	t.Run("serve", func(t *testing.T) { assertServeNilOptionCases(t, validOpts) })
}

func assertRunWithHostNilCases(t *testing.T, host serverHost, valid serveOptions) {
	t.Helper()
	t.Run("nil ctx", func(t *testing.T) {
		if err := runWithHost(nil, host, func() (serveOptions, error) { return valid, nil }); !errors.Is(err, errNilComponent) { //nolint:staticcheck // testing nil context guard
			t.Fatalf("runWithHost(nil ctx) = %v, want %v", err, errNilComponent)
		}
	})
	t.Run("nil host", func(t *testing.T) {
		if err := runWithHost(t.Context(), nil, func() (serveOptions, error) { return valid, nil }); !errors.Is(err, errNilComponent) {
			t.Fatalf("runWithHost(nil host) = %v, want %v", err, errNilComponent)
		}
	})
	t.Run("nil prepare", func(t *testing.T) {
		if err := runWithHost(t.Context(), host, nil); !errors.Is(err, errNilComponent) {
			t.Fatalf("runWithHost(nil prepare) = %v, want %v", err, errNilComponent)
		}
	})
}

func assertServeNilOptionCases(t *testing.T, valid serveOptions) {
	t.Helper()
	t.Run("nil ctx", func(t *testing.T) {
		if err := serve(nil, valid); !errors.Is(err, errNilComponent) { //nolint:staticcheck // testing nil context guard
			t.Fatalf("serve(nil ctx) = %v, want %v", err, errNilComponent)
		}
	})
	tests := []struct {
		name string
		opts serveOptions
	}{
		{name: "nil listener", opts: serveOptions{handler: valid.handler, timeout: valid.timeout, newServer: valid.newServer}},
		{name: "nil handler", opts: serveOptions{listener: valid.listener, timeout: valid.timeout, newServer: valid.newServer}},
		{name: "nil timeout", opts: serveOptions{listener: valid.listener, handler: valid.handler, newServer: valid.newServer}},
		{name: "nil server factory", opts: serveOptions{listener: valid.listener, handler: valid.handler, timeout: valid.timeout}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := serve(t.Context(), tt.opts); !errors.Is(err, errNilComponent) {
				t.Fatalf("serve(%s) = %v, want %v", tt.name, err, errNilComponent)
			}
		})
	}
}
