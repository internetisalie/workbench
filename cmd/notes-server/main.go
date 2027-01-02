// Command notes-server keeps notes in a database and serves them to the demo. It has no
// sign-in: whoever reaches its address can read and write.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	appnotebooks "github.com/internetisalie/workbench/demo/app/notebooks"
	"github.com/internetisalie/workbench/demo/app/storage"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notebooks"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/config"
	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	serverReadHeaderLimit = 5 * time.Second
	serverShutdownTimeout = 5 * time.Second
)

var (
	errNilComponent        = errors.New("nil component")
	errServerShutdownLimit = errors.New("notes server shutdown timed out")
	errUnexpectedServeExit = errors.New("notes server stopped before shutdown was requested")
)

type timeoutFunc = func(context.Context, time.Duration) (context.Context, context.CancelFunc)

type httpServer interface {
	Serve(net.Listener) error
	Shutdown(context.Context) error
	Close() error
}

type serveOptions struct {
	listener  net.Listener
	handler   http.Handler
	timeout   timeoutFunc
	newServer func(context.Context, http.Handler) httpServer
}

type trackedHandler struct {
	next   http.Handler
	mu     sync.Mutex
	closed bool
	active sync.WaitGroup
}

func (h *trackedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.admit() {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	defer h.active.Done()
	h.next.ServeHTTP(w, r)
}

func (h *trackedHandler) admit() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.active.Add(1)
	return true
}

func (h *trackedHandler) closeAdmission() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
}

func (h *trackedHandler) closeAndDrain() {
	h.closeAdmission()
	h.active.Wait()
}

// setup is what one run of the notes server is made of.
type setup struct {
	file      string // of the database
	listen    func(context.Context) (net.Listener, error)
	timeout   timeoutFunc
	newServer func(context.Context, http.Handler) httpServer
}

func main() {
	address := flag.String("listen", "127.0.0.1:7070", "address to listen on")
	file := flag.String("file", "shared.db", "file of the database that keeps the notes")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, setup{
		file: *file,
		listen: func(ctx context.Context) (net.Listener, error) {
			return new(net.ListenConfig).Listen(ctx, "tcp", *address)
		},
		timeout:   context.WithTimeout,
		newServer: defaultHTTPServer,
	})
	stop()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run serves the notes until ctx ends. The components stop once no request uses them.
func run(ctx context.Context, s setup) (err error) {
	observer := observe.New(slog.NewTextHandler(os.Stderr, nil))
	defer func() { err = errors.Join(err, observer.Close(context.WithoutCancel(ctx))) }()
	app, err := config.NewApplication("notes-server",
		[]config.LoadOptionsFunc{config.LoadOptionOverrides(map[string]string{"storage.path": s.file})},
		observer.NewModule(), storage.Module,
		inject.Child("notes", observer.NewModule(), appnotebooks.Module))
	if err != nil {
		return err
	}
	return app.Run(ctx, s.command())
}

// children are the children of the application that the command uses.
type children struct {
	Notes *inject.Handle[*notebooks.API] `inject:"notes"`
}

// command serves the notebook of Shared.
func (s setup) command() inject.Command {
	return inject.Command{Name: "serve", Run: func(ctx context.Context, c children) error {
		if err := started(ctx, c.Notes); err != nil {
			return err
		}
		listener, err := s.listen(ctx)
		if err != nil {
			return err
		}
		shared := supply.Of(c.Notes, func(api *notebooks.API) notes.Notes { return api.Book("shared") })
		return serve(ctx, serveOptions{
			listener: listener, handler: supply.Handler(shared),
			timeout: s.timeout, newServer: s.newServer,
		})
	}}
}

// started returns why the notebooks could not start, if they could not.
func started(ctx context.Context, handle *inject.Handle[*notebooks.API]) error {
	_, err := inject.Call(ctx, handle, func(context.Context, *notebooks.API) (struct{}, error) {
		return struct{}{}, nil
	})
	return err
}

func defaultHTTPServer(ctx context.Context, handler http.Handler) httpServer {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: serverReadHeaderLimit,
		BaseContext:       func(net.Listener) context.Context { return ctx }, // ends the waiting requests
	}
}

func serve(ctx context.Context, opts serveOptions) error {
	if err := validateServeOptions(ctx, opts); err != nil {
		return err
	}
	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()
	tracked := &trackedHandler{next: opts.handler}
	server := opts.newServer(serveCtx, tracked)
	return runServerLoop(serveCtx, serverRunner{
		parentDone:  ctx.Done(),
		cancelServe: cancelServe,
		listener:    opts.listener,
		tracked:     tracked,
		server:      server,
		timeout:     opts.timeout,
	})
}

func validateServeOptions(ctx context.Context, opts serveOptions) error {
	if ctx == nil {
		return fmt.Errorf("serve: context: %w", errNilComponent)
	}
	if opts.listener == nil {
		return fmt.Errorf("serve: listener: %w", errNilComponent)
	}
	if opts.handler == nil {
		return fmt.Errorf("serve: handler: %w", errNilComponent)
	}
	if opts.timeout == nil {
		return fmt.Errorf("serve: timeout: %w", errNilComponent)
	}
	if opts.newServer == nil {
		return fmt.Errorf("serve: server factory: %w", errNilComponent)
	}
	return nil
}

type serverRunner struct {
	parentDone  <-chan struct{}
	cancelServe context.CancelFunc
	listener    net.Listener
	tracked     *trackedHandler
	server      httpServer
	timeout     timeoutFunc
}

func runServerLoop(serveCtx context.Context, r serverRunner) error {
	var requested atomic.Bool
	var waiterWG sync.WaitGroup
	var shutdownErr error
	waiterWG.Go(func() {
		shutdownErr = waitForServerStop(serveCtx, r, &requested)
	})
	var finished bool
	defer func() {
		if !finished {
			r.cancelServe()
			waiterWG.Wait()
			r.tracked.closeAndDrain()
		}
	}()
	serveErr := r.server.Serve(r.listener)
	r.cancelServe()
	waiterWG.Wait()
	r.tracked.closeAndDrain()
	finished = true
	return classifyServeOutcome(serveErr, shutdownErr, requested.Load())
}

func waitForServerStop(serveCtx context.Context, r serverRunner, requested *atomic.Bool) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("shutdown waiter panicked: %v", v)
		}
	}()
	<-serveCtx.Done()
	select {
	case <-r.parentDone:
		requested.Store(true)
	default:
	}
	return stopHTTPServer(r.timeout, r.tracked, r.server)
}

func stopHTTPServer(timeout timeoutFunc, tracked *trackedHandler, server httpServer) error {
	shutdownCtx, cancel := timeout(context.Background(), serverShutdownTimeout)
	defer cancel()
	err := server.Shutdown(shutdownCtx)
	if err == nil {
		return nil
	}
	tracked.closeAdmission()
	closeErr := server.Close()
	if shutdownCtx.Err() != nil {
		err = fmt.Errorf("server shutdown: %w", errServerShutdownLimit)
	}
	return errors.Join(err, closeErr)
}

func classifyServeOutcome(serveErr, shutdownErr error, requested bool) error {
	if requested && errors.Is(serveErr, http.ErrServerClosed) {
		return shutdownErr
	}
	if serveErr == nil && !requested {
		return errors.Join(errUnexpectedServeExit, shutdownErr)
	}
	return errors.Join(serveErr, shutdownErr)
}
