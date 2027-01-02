//go:build integration

// Package integration repeats proofs 7 and 8 with the notes server in a container. It is a
// module of its own, which keeps the container library out of the workbench's go.mod.
// Run it from the repository root with make test-integration.
package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/containers"
	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	every        = 50 * time.Millisecond
	readyTimeout = 2 * time.Second
	readyURL     = "http://%s/notes"

	sourceRoot    = "../../.."
	serverPackage = "./cmd/notes-server"
	serverBinary  = "server"
	serverBuild   = "CGO_ENABLED=0"
	programDir    = "/program"
	entrypoint    = programDir + "/" + serverBinary

	containerName = "workbench-notes"
	image         = "alpine"
	imageTag      = "3.22"
	serverPort    = "7070"
	listenArg     = "-listen=0.0.0.0:" + serverPort
	databaseArg   = "-file=/tmp/shared.db"
	memoryBytes   = 256 << 20
	cpus          = 1
)

func startServer(t *testing.T) *containers.Resource {
	t.Helper()
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, serverBinary), serverPackage)
	build.Dir = sourceRoot
	build.Env = append(os.Environ(), serverBuild)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	program, err := containers.CreateVolume(t.Context(), containers.VolumeConfig{Source: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { purge(t, program.Purge) })
	return launchServer(t, program)
}

func launchServer(t *testing.T, program *containers.Volume) *containers.Resource {
	t.Helper()
	server, err := containers.StartContainerContext(t.Context(), containers.ContainerConfig{
		Name:       containerName,
		Repository: image,
		Tag:        imageTag,
		Port:       serverPort,
		Ephemeral:  true,
		User:       fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		Entrypoint: []string{entrypoint},
		Cmd:        []string{listenArg, databaseArg},
		Volumes:    []containers.VolumeMount{{Volume: program, Target: programDir, ReadOnly: true}},
		Limits:     containers.Limits{MemoryBytes: memoryBytes, CPUs: cpus},
		Ready:      func(address string) error { return ready(t.Context(), address) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { purge(t, server.Purge) })
	return server
}

func ready(ctx context.Context, address string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf(readyURL, address), nil)
	if err != nil {
		return fmt.Errorf("prepare readiness probe: %w", err)
	}
	client := http.Client{Timeout: readyTimeout}
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("probe notes server: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return errors.New(response.Status)
	}
	return nil
}

func purge(t *testing.T, fn func() error) {
	if err := fn(); err != nil {
		t.Error(err)
	}
}

// clients are two components for the server: one directly, one over a line that is cut.
type clients struct {
	Direct *inject.Handle[notes.Notes] `inject:"direct"`
	Shared *inject.Handle[notes.Notes] `inject:"shared"`
}

// connect runs a container with both clients, and calls test while they run.
func connect(t *testing.T, direct, shared string, test func(clients)) {
	t.Helper()
	observer := observe.New(nil)
	defer purge(t, func() error { return observer.Close(context.Background()) })
	app, err := inject.NewContainer("test", observer.NewModule(),
		inject.Child("direct", observer.NewModule(), supply.FromServer(direct, every)),
		inject.Child("shared", observer.NewModule(), supply.FromServer(shared, every)))
	if err != nil {
		t.Fatal(err)
	}
	err = app.Run(t.Context(), inject.Command{Name: "test", Run: func(_ context.Context, c clients) error {
		test(c)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func of(handle *inject.Handle[notes.Notes]) notes.Notes {
	return supply.Of(handle, func(n notes.Notes) notes.Notes { return n })
}

func TestServerInContainer(t *testing.T) {
	server := startServer(t)
	address := "http://" + server.HostPort()
	line := notestest.NewLine(t, address)
	connect(t, address, line.URL, func(c clients) {
		t.Run("behavior", func(t *testing.T) { notestest.Behavior(t, of(c.Direct)) })
		t.Run("lost answer", func(t *testing.T) {
			notestest.LostAnswer(t, notestest.Lossy{Service: of(c.Shared), Line: line, Restart: func() {
				restart(t, server, address)
			}})
		})
	})
}

// restart restarts the server, which keeps its address and its database.
func restart(t *testing.T, server *containers.Resource, address string) {
	t.Helper()
	if err := server.Restart(t.Context(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if now := "http://" + server.HostPort(); now != address {
		t.Fatalf("the server moved from %s to %s", address, now)
	}
}
