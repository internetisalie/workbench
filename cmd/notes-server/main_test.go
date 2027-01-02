package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/internetisalie/workbench/demo/database"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notebooks"
)

// hung only fails a test that would not end.
const hung = 10 * time.Second

// expiring is a timeout that expires when the test says so.
type expiring struct {
	delay  time.Duration
	expire func()
}

// fakeTimeout hands each timeout that is asked of it to the test.
func fakeTimeout(waits chan<- expiring) timeoutFunc {
	return func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		child, cancel := context.WithCancelCause(parent)
		waits <- expiring{delay: d, expire: func() { cancel(context.DeadlineExceeded) }}
		return child, func() { cancel(context.Canceled) }
	}
}

// stubServer returns from Serve what it is told to, and asks nothing of anybody.
type stubServer struct {
	serveErr error
	shutDown atomic.Bool
}

func (s *stubServer) Serve(net.Listener) error { return s.serveErr }

func (s *stubServer) Shutdown(context.Context) error {
	s.shutDown.Store(true)
	return nil
}

func (s *stubServer) Close() error { return nil }

type noopListener struct{}

func (noopListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (noopListener) Close() error              { return nil }
func (noopListener) Addr() net.Addr            { return &net.TCPAddr{} }

func listenLocal(ctx context.Context) (net.Listener, error) {
	return new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
}

// listening is a server's listen function that tells the test the address.
func listening(address chan<- string) func(context.Context) (net.Listener, error) {
	return func(ctx context.Context) (net.Listener, error) {
		listener, err := listenLocal(ctx)
		if err == nil {
			address <- listener.Addr().String()
		}
		return listener, err
	}
}

func databaseFile(t *testing.T) string { return filepath.Join(t.TempDir(), "shared.db") }

// shared returns the notes that the database at path has of Shared.
func shared(t *testing.T, path string) []notes.Note {
	t.Helper()
	owner, err := database.New(database.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := owner.Shutdown(); err != nil {
			t.Error(err)
		}
	}()
	access, err := database.Borrow(owner)
	if err != nil {
		t.Fatal(err)
	}
	api, err := notebooks.New(access)
	if err != nil {
		t.Fatal(err)
	}
	list, err := api.Book("shared").List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return list.Notes
}

// running is a run of the notes server on a goroutine of its own.
type running struct {
	ctx    context.Context // ends if the test takes too long
	stop   context.CancelFunc
	result chan error
	done   sync.WaitGroup
}

func start(t *testing.T, s setup) *running {
	t.Helper()
	bounded, cancelBound := context.WithTimeout(t.Context(), hung)
	ctx, stop := context.WithCancel(t.Context())
	r := &running{ctx: bounded, stop: stop, result: make(chan error, 1)}
	r.done.Go(func() { r.result <- run(ctx, s) })
	t.Cleanup(func() {
		stop()
		r.done.Wait()
		cancelBound()
	})
	return r
}

// end returns what the run returned.
func (r *running) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.result:
		return err
	case <-r.ctx.Done():
		t.Fatal("the server did not end")
		return nil
	}
}

// receive returns what arrives on from, unless the run ends first.
func receive[T any](t *testing.T, r *running, from <-chan T) (got T) {
	t.Helper()
	select {
	case got = <-from:
	case err := <-r.result:
		t.Fatalf("the server ended: %v", err)
	case <-r.ctx.Done():
		t.Fatal("nothing arrived")
	}
	return got
}

// The server keeps what it is sent in the notebook of Shared.
func TestServerKeepsNotesOfShared(t *testing.T) {
	path, address := databaseFile(t), make(chan string, 1)
	r := start(t, setup{file: path, listen: listening(address), timeout: context.WithTimeout, newServer: defaultHTTPServer})
	post := `{"number":"1","text":"one"}`
	request, err := http.NewRequestWithContext(r.ctx, http.MethodPost, "http://"+receive(t, r, address)+"/notes", strings.NewReader(post))
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil || response.StatusCode != http.StatusOK {
		t.Fatal(response.Status, err)
	}
	r.stop()
	if err := r.end(t); err != nil {
		t.Fatal(err)
	}
	if got := shared(t, path); !slices.Equal(got, []notes.Note{{ID: "NOTE-1", Text: "one"}}) {
		t.Fatalf("Shared has %+v", got)
	}
}

// A database that does not open ends the server with the reason, before it listens.
func TestServerWithoutItsDatabase(t *testing.T) {
	path := databaseFile(t)
	if err := os.WriteFile(path, []byte(strings.Repeat("not a database\n", 10)), 0o600); err != nil {
		t.Fatal(err)
	}
	var listened atomic.Bool
	err := run(t.Context(), setup{
		file: path, timeout: context.WithTimeout, newServer: defaultHTTPServer,
		listen: func(ctx context.Context) (net.Listener, error) {
			listened.Store(true)
			return listenLocal(ctx)
		},
	})
	if err == nil || !strings.Contains(err.Error(), "file is not a database") || listened.Load() {
		t.Fatalf("run = %v, listened %t", err, listened.Load())
	}
}

// A server that returns by itself is stopped like any other, and its error is the server's.
func TestServeUnexpectedReturn(t *testing.T) {
	boom := errors.New("accept failed")
	for name, c := range map[string]struct{ served, want error }{
		"unexpected serve error":      {served: boom, want: boom},
		"unrequested ErrServerClosed": {served: http.ErrServerClosed, want: http.ErrServerClosed},
		"unexpected nil return":       {served: nil, want: errUnexpectedServeExit},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubServer{serveErr: c.served}
			err := run(t.Context(), setup{
				file: databaseFile(t), timeout: context.WithTimeout,
				listen:    func(context.Context) (net.Listener, error) { return noopListener{}, nil },
				newServer: func(context.Context, http.Handler) httpServer { return stub },
			})
			if !errors.Is(err, c.want) || !stub.shutDown.Load() {
				t.Fatalf("run = %v, want %v, shut down %t", err, c.want, stub.shutDown.Load())
			}
		})
	}
}

// held is a request that stays in its handler until the test lets it go.
type held struct {
	entered, release chan struct{}
	status           atomic.Int32 // of the notes' answer, once let go
}

// hold puts h before the notes' handler of a server.
func (h *held) hold(ctx context.Context, tracked http.Handler) httpServer {
	within := tracked.(*trackedHandler)
	next := within.next
	within.next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(h.entered)
		<-h.release
		answer := httptest.NewRecorder()
		next.ServeHTTP(answer, r.WithContext(context.WithoutCancel(r.Context())))
		h.status.Store(int32(answer.Code))
	})
	return defaultHTTPServer(ctx, tracked)
}

// ask sends a request that will be held, and reports how it ended.
func ask(ctx context.Context, address string, ended chan<- error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/notes", nil)
	if err != nil {
		ended <- err
		return
	}
	response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(request)
	if err != nil {
		ended <- err
		return
	}
	ended <- response.Body.Close()
}

// A request that is still held at the limit of a requested stop loses its connection, the
// limit is reported, and the database stays open until the handler has returned.
func TestServeHeldHandler(t *testing.T) {
	h := &held{entered: make(chan struct{}), release: make(chan struct{})}
	address, waits := make(chan string, 1), make(chan expiring, 1)
	r := start(t, setup{file: databaseFile(t), listen: listening(address), timeout: fakeTimeout(waits), newServer: h.hold})
	release := sync.OnceFunc(func() { close(h.release) })
	defer release()
	ended := make(chan error, 1)
	var asking sync.WaitGroup
	defer asking.Wait()
	at := receive(t, r, address)
	asking.Go(func() { ask(r.ctx, at, ended) })
	receive(t, r, h.entered)
	r.stop()
	limit := receive(t, r, waits)
	if limit.delay != serverShutdownTimeout {
		t.Fatalf("the stop may take %v", limit.delay)
	}
	limit.expire()
	if err := receive(t, r, ended); err == nil || r.ctx.Err() != nil {
		t.Fatalf("the connection was not closed: %v", err)
	}
	release()
	if err := r.end(t); !errors.Is(err, errServerShutdownLimit) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run = %v, want %v", err, errServerShutdownLimit)
	}
	if status := h.status.Load(); status != http.StatusOK {
		t.Fatalf("the held handler got %d from the notes", status)
	}
}

type cutoffServer struct {
	serveFn    func() error
	shutdownFn func(context.Context) error
	closeFn    func()
}

func (s *cutoffServer) Serve(net.Listener) error { return s.serveFn() }

func (s *cutoffServer) Shutdown(ctx context.Context) error {
	if s.shutdownFn != nil {
		return s.shutdownFn(ctx)
	}
	return nil
}

func (s *cutoffServer) Close() error {
	if s.closeFn != nil {
		s.closeFn()
	}
	return nil
}

// dispatch sends a request to h without a connection and returns the status.
func dispatch(h http.Handler) int {
	answer := httptest.NewRecorder()
	h.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/notes", nil))
	return answer.Code
}

// A handler that is dispatched once serving has ended does not reach the notes.
func TestServeRejectsLateDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reached atomic.Int32
	var tracked http.Handler
	err := serve(ctx, serveOptions{
		listener: noopListener{}, timeout: context.WithTimeout,
		handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }),
		newServer: func(_ context.Context, h http.Handler) httpServer {
			tracked = h
			return &cutoffServer{serveFn: func() error { cancel(); return http.ErrServerClosed }}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if code := dispatch(tracked); code != http.StatusServiceUnavailable || reached.Load() != 0 {
		t.Fatalf("a late request got %d and reached the notes %d times", code, reached.Load())
	}
}

// At the limit, no more requests are admitted before the connections close.
func TestServeClosesAdmissionBeforeItsConnections(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reached, atClose atomic.Int32
	var tracked http.Handler
	waits := make(chan expiring, 1)
	stub := &cutoffServer{
		serveFn: func() error { cancel(); return http.ErrServerClosed },
		shutdownFn: func(bounded context.Context) error {
			(<-waits).expire()
			<-bounded.Done()
			return bounded.Err()
		},
		closeFn: func() { atClose.Store(int32(dispatch(tracked))) },
	}
	err := serve(ctx, serveOptions{
		listener: noopListener{}, timeout: fakeTimeout(waits),
		handler:   http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }),
		newServer: func(_ context.Context, h http.Handler) httpServer { tracked = h; return stub },
	})
	if !errors.Is(err, errServerShutdownLimit) || atClose.Load() != http.StatusServiceUnavailable || reached.Load() != 0 {
		t.Fatalf("err %v, a request got %d and reached the notes %d times", err, atClose.Load(), reached.Load())
	}
}

// A request admitted before serving ends returns before serve does.
func TestServeWaitsForAdmittedRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered, release := make(chan struct{}), make(chan struct{})
		var asking sync.WaitGroup
		defer asking.Wait()
		var tracked http.Handler
		stub := &cutoffServer{serveFn: func() error {
			asking.Go(func() { dispatch(tracked) })
			<-entered
			cancel()
			return http.ErrServerClosed
		}}
		returned := make(chan error, 1)
		asking.Go(func() {
			returned <- serve(ctx, serveOptions{
				listener: noopListener{}, timeout: context.WithTimeout,
				handler:   http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(entered); <-release }),
				newServer: func(_ context.Context, h http.Handler) httpServer { tracked = h; return stub },
			})
		})
		synctest.Wait()
		select {
		case err := <-returned:
			t.Errorf("serve returned with a request in its handler: %v", err)
		default:
		}
		close(release)
	})
}

func TestServeRejectsNilComponents(t *testing.T) {
	valid := serveOptions{
		listener: noopListener{}, handler: http.NewServeMux(),
		timeout: context.WithTimeout, newServer: defaultHTTPServer,
	}
	for name, remove := range map[string]func(*serveOptions){
		"listener":       func(o *serveOptions) { o.listener = nil },
		"handler":        func(o *serveOptions) { o.handler = nil },
		"timeout":        func(o *serveOptions) { o.timeout = nil },
		"server factory": func(o *serveOptions) { o.newServer = nil },
	} {
		t.Run(name, func(t *testing.T) {
			options := valid
			remove(&options)
			if err := serve(t.Context(), options); !errors.Is(err, errNilComponent) {
				t.Fatalf("serve = %v, want %v", err, errNilComponent)
			}
		})
	}
	t.Run("context", func(t *testing.T) {
		var none context.Context
		if err := serve(none, valid); !errors.Is(err, errNilComponent) {
			t.Fatalf("serve = %v, want %v", err, errNilComponent)
		}
	})
}
