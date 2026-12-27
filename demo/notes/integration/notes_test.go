//go:build integration

// Package integration repeats proofs 7 and 8 with the notes server in a container. It is a
// module of its own, which keeps the container library out of the workbench's go.mod.
// Run it here: go test -tags integration ./...
package integration

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/containers"
	"code.internetisalie.net/glimmer/component"
)

const every = 50 * time.Millisecond

func startServer(t *testing.T) *containers.Resource {
	t.Helper()
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "server"), "./cmd/notes-server")
	build.Dir = "../../.."
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	program, err := containers.CreateVolume(t.Context(), containers.VolumeConfig{Source: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { purge(t, program.Purge) })
	server, err := containers.StartContainerContext(t.Context(), containers.ContainerConfig{
		Name: "workbench-notes", Repository: "alpine", Tag: "3.22", Port: "7070", Ephemeral: true,
		Entrypoint: []string{"/program/server"},
		Cmd:        []string{"-listen=0.0.0.0:7070", "-file=/notes"},
		Volumes:    []containers.VolumeMount{{Volume: program, Target: "/program", ReadOnly: true}},
		Limits:     containers.Limits{MemoryBytes: 256 << 20, CPUs: 1},
		Ready: func(address string) error {
			response, err := http.Get("http://" + address + "/notes")
			if err != nil {
				return err
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return errors.New(response.Status)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { purge(t, server.Purge) })
	return server
}

func purge(t *testing.T, fn func() error) {
	if err := fn(); err != nil {
		t.Error(err)
	}
}

func TestServerInContainer(t *testing.T) {
	server := startServer(t)
	address := "http://" + server.HostPort()
	line := notestest.NewLine(t, address)
	host, err := component.Start(t.Context(), component.NewPlan(
		supply.FromServer("Direct", address, "", every),
		supply.FromServer("Shared", line.URL, "", every),
		supply.InFile("Work", filepath.Join(t.TempDir(), "work"), ""),
		supply.InFile("Home", filepath.Join(t.TempDir(), "home"), ""),
	), component.Options{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { purge(t, func() error { return host.Close(context.Background()) }) })

	t.Run("behavior", func(t *testing.T) { notestest.Behavior(t, supply.Of(host, "Direct")) })
	t.Run("lost answer", func(t *testing.T) {
		notestest.LostAnswer(t, supply.Of(host, "Shared"), line, func() {
			if err := server.Restart(t.Context(), 5*time.Second); err != nil {
				t.Fatal(err)
			}
			if now := "http://" + server.HostPort(); now != address {
				t.Fatalf("the server moved from %s to %s", address, now)
			}
			for _, instance := range []string{"Work", "Home"} {
				if view := supply.Health(host, instance); view.State != component.Ready {
					t.Errorf("%s: %+v", instance, view)
				}
			}
		})
	})
}
