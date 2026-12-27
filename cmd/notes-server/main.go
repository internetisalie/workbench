// Command notes-server keeps notes in a file and serves them to the demo. It has no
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
	"syscall"
	"time"

	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/component"
)

func main() {
	address := flag.String("listen", "127.0.0.1:7070", "address to listen on")
	file := flag.String("file", "shared.notes", "file that keeps the notes")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *address, *file); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, address, file string) (err error) {
	const instance = "Server"
	host, err := component.Start(ctx, component.NewPlan(supply.InFile(instance, file, "a server keeps its own notes")),
		component.Options{Name: "notes-server", Log: slog.NewTextHandler(os.Stderr, nil)})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, host.Close(context.WithoutCancel(ctx))) }()
	if health := supply.Health(host, instance); health.State != component.Ready {
		return errors.New(health.Reason)
	}
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           supply.Handler(supply.Of(host, instance)),
		ReadHeaderTimeout: 5 * time.Second,
		// Ends the requests that wait for a change.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan error, 1)
	go func() {
		<-ctx.Done()
		ending, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		stopped <- server.Shutdown(ending)
	}()
	if err = server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-stopped
}
