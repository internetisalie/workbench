package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/notes/supply"
)

const testWaitLimit = 10 * time.Second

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
	clientDone := startHeldHTTPRequest(wg, args.listener.Addr().String())
	waitChannel(t, args.entered, "handler did not enter")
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if args.order != nil {
				args.order.add("handler-exit")
			}
		}()
		close(args.entered)
		<-args.release
		next.ServeHTTP(w, r)
	})
}

func startHeldHTTPRequest(wg *sync.WaitGroup, addr string) <-chan runOutcome {
	done := make(chan runOutcome, 1)
	wg.Go(func() {
		defer recoverRunOutcome(done)
		done <- runOutcome{err: doHeldHTTPRequest(addr)}
	})
	return done
}

func doHeldHTTPRequest(addr string) error {
	client := &http.Client{Timeout: testWaitLimit}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr+"/notes", nil)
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
		if w.delay != serverShutdownTimeout {
			t.Fatalf("shutdown delay = %v, want %v", w.delay, serverShutdownTimeout)
		}
		w.expire()
	case <-waitCtx.Done():
		t.Fatal("timed out waiting for shutdown timeout registration")
	}
}

func assertClientInterrupted(t *testing.T, clientDone <-chan runOutcome) {
	t.Helper()
	err := readRunOutcome(t, clientDone, "client connection was not forced closed on shutdown timeout")
	if err == nil {
		t.Fatal("held client request succeeded; expected forced connection close")
	}
}

func assertProviderStillLive(t *testing.T, host *countingHost) {
	t.Helper()
	if got := host.closes.Load(); got != 0 {
		t.Fatalf("host.Close ran %d times while handler remained active", got)
	}
	if _, err := supply.Of(host.inner, serverInstance).List(t.Context()); err != nil {
		t.Fatalf("provider unavailable while handler active: %v", err)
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

func waitChannel(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testWaitLimit)
	defer cancel()
	select {
	case <-ch:
	case <-waitCtx.Done():
		t.Fatal(msg)
	}
}

func assertClosedChannel(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal(msg)
	}
}

func TestServeRejectsNilComponents(t *testing.T) {
	host := startTestHost(t)
	validOpts := serveOptions{
		listener:  noopListener{},
		handler:   http.NewServeMux(),
		timeout:   context.WithTimeout,
		newServer: defaultHTTPServer,
	}
	if err := runWithHost(t.Context(), nil, func() (serveOptions, error) { return validOpts, nil }); !errors.Is(err, errNilComponent) {
		t.Fatalf("runWithHost(nil host) = %v, want %v", err, errNilComponent)
	}
	if err := runWithHost(t.Context(), host, nil); !errors.Is(err, errNilComponent) {
		t.Fatalf("runWithHost(nil prepare) = %v, want %v", err, errNilComponent)
	}
	if err := serve(nil, validOpts); !errors.Is(err, errNilComponent) { //nolint:staticcheck // testing nil context guard
		t.Fatalf("serve(nil ctx) = %v, want %v", err, errNilComponent)
	}
	bad := []serveOptions{
		{handler: validOpts.handler, timeout: validOpts.timeout, newServer: validOpts.newServer},
		{listener: validOpts.listener, timeout: validOpts.timeout, newServer: validOpts.newServer},
		{listener: validOpts.listener, handler: validOpts.handler, newServer: validOpts.newServer},
		{listener: validOpts.listener, handler: validOpts.handler, timeout: validOpts.timeout},
	}
	for i, opts := range bad {
		if err := serve(t.Context(), opts); !errors.Is(err, errNilComponent) {
			t.Fatalf("case %d: serve() = %v, want %v", i, err, errNilComponent)
		}
	}
}
