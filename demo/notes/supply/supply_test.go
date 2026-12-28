package supply_test

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const every = 20 * time.Millisecond

func start(t *testing.T, rows ...supply.Row) *supply.Host {
	t.Helper()
	host, err := supply.Start(t.Context(), "test", nil, rows...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return host
}

func file(t *testing.T) string { return filepath.Join(t.TempDir(), "notes") }

// serve runs a server in this process.
func serve(t *testing.T, listen, path string) (address string, stop func()) {
	t.Helper()
	host := start(t, supply.InFile("Server", path, ""))
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: supply.Handler(supply.Of(host, "Server"))}
	go func() { _ = server.Serve(listener) }()
	stop = func() {
		_ = server.Close()
		_ = host.Close(context.Background())
	}
	t.Cleanup(stop)
	return "http://" + listener.Addr().String(), stop
}

func state(t *testing.T, host *supply.Host, instance string, want observe.State) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		view := supply.Health(host, instance)
		if view.State == want {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s is %s, %s; want %s", instance, view.State, view.Reason, want)
		}
	}
}

// Proof 7. The integration test repeats it with a server in a container.
func TestBehavior(t *testing.T) {
	address, _ := serve(t, "127.0.0.1:0", file(t))
	for name, row := range map[string]supply.Row{
		"in this process": supply.InFile("Tested", file(t), ""),
		"from a server":   supply.FromServer("Tested", address, "", every),
	} {
		t.Run(name, func(t *testing.T) {
			host := start(t, row)
			service := supply.Of(host, "Tested")
			notestest.Behavior(t, service)
			state(t, host, "Tested", observe.Ready)

			waiting := make(chan error, 1)
			go func() {
				list, _ := service.List(t.Context())
				_, err := service.Changes(t.Context(), list.At, time.Minute)
				waiting <- err
			}()
			time.Sleep(20 * time.Millisecond)
			if err := host.Stop(t.Context(), "Tested"); err != nil {
				t.Fatal(err)
			}
			if err := <-waiting; err == nil {
				t.Fatal("waiting for changes ended without an error")
			}
			if _, err := service.List(t.Context()); !errors.Is(err, notes.ErrStopped) {
				t.Fatal(err)
			}
			if r := service.Write(t.Context(), notes.Request{Number: "1", Text: "late"}); r.Outcome != notes.Refused {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// Proof 8 without the panel. The integration test repeats it with a server in a container.
func TestLostAnswer(t *testing.T) {
	path := file(t)
	address, stop := serve(t, "127.0.0.1:0", path)
	line := notestest.NewLine(t, address)
	host := start(t, supply.InFile("Work", file(t), ""), supply.FromServer("Shared", line.URL, "", every))
	state(t, host, "Shared", observe.Ready)
	notestest.LostAnswer(t, supply.Of(host, "Shared"), line, func() {
		state(t, host, "Shared", observe.Unreachable)
		state(t, host, "Work", observe.Ready)
		stop()
		serve(t, address[len("http://"):], path)
	})
	state(t, host, "Shared", observe.Ready)
}

// Changes that happen while the line is cut arrive once it is back.
func TestReconnectMissesNothing(t *testing.T) {
	address, _ := serve(t, "127.0.0.1:0", file(t))
	line := notestest.NewLine(t, address)
	host := start(t, supply.FromServer("Direct", address, "", every), supply.FromServer("Shared", line.URL, "", every))
	seen := make(chan notes.Following, 100)
	go notes.Follow(t.Context(), supply.Of(host, "Shared"), every, func(now notes.Following) { seen <- now })
	next := func(ok func(notes.Following) bool) notes.Following {
		t.Helper()
		for {
			select {
			case now := <-seen:
				if ok(now) {
					return now
				}
			case <-time.After(10 * time.Second):
				t.Fatal("nothing seen")
			}
		}
	}
	next(func(now notes.Following) bool { return now.Known && now.Err == nil })
	line.Cut()
	next(func(now notes.Following) bool { return now.Known && now.Err != nil })
	direct := supply.Of(host, "Direct")
	for _, text := range []string{"a", "b"} {
		if r := direct.Write(t.Context(), notes.Request{Number: rand.Text(), Text: text}); r.Outcome != notes.Accepted {
			t.Fatalf("%+v", r)
		}
	}
	line.Restore()
	now := next(func(now notes.Following) bool { return now.Err == nil })
	if want := []notes.Note{{ID: "NOTE-1", Text: "a"}, {ID: "NOTE-2", Text: "b"}}; !slices.Equal(now.List.Notes, want) {
		t.Fatalf("%+v", now)
	}
}

func TestNumbersAndNotesSurviveARestart(t *testing.T) {
	path := file(t)
	host := start(t, supply.InFile("Work", path, ""))
	request := notes.Request{Number: "1", Text: "kept"}
	first := supply.Of(host, "Work").Write(t.Context(), request)
	old := supply.Of(host, "Work")

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"request":{"number":"2"`) // cut off in the middle
	_ = f.Close()
	if err := host.Restart(t.Context(), "Work"); err != nil {
		t.Fatal(err)
	}
	if _, err := old.List(t.Context()); !errors.Is(err, notes.ErrStopped) {
		t.Fatalf("the old generation: %v", err)
	}
	work := supply.Of(host, "Work")
	if again := work.Write(t.Context(), request); again != first || first.Outcome != notes.Accepted {
		t.Fatalf("%+v, then %+v", first, again)
	}
	work.Write(t.Context(), notes.Request{Number: "2", Text: "next"})
	if err := host.Restart(t.Context(), "Work"); err != nil {
		t.Fatal(err)
	}
	list, err := supply.Of(host, "Work").List(t.Context())
	if err != nil || !slices.Equal(list.Notes, []notes.Note{{ID: "NOTE-1", Text: "kept"}, {ID: "NOTE-2", Text: "next"}}) {
		t.Fatalf("%+v, %v", list, err)
	}
}

func TestConcurrentRestartsKeepTheRunningInstance(t *testing.T) {
	host := start(t, supply.InFile("Work", file(t), ""))
	var restarts sync.WaitGroup
	for range 2 {
		restarts.Go(func() { _ = host.Restart(t.Context(), "Work") })
	}
	restarts.Wait()
	if _, err := supply.Of(host, "Work").List(t.Context()); err != nil {
		t.Fatalf("the running instance is gone: %v", err)
	}
	state(t, host, "Work", observe.Ready)
}

func TestHealthAfterRestartShowsTheNewInstance(t *testing.T) {
	host := start(t, supply.InFile("Work", file(t), ""))
	state(t, host, "Work", observe.Ready)
	before := supply.Health(host, "Work")
	if err := host.Restart(t.Context(), "Work"); err != nil {
		t.Fatal(err)
	}
	state(t, host, "Work", observe.Ready)
	after := supply.Health(host, "Work")
	if after.Number == before.Number || after.State != observe.Ready {
		t.Fatalf("before %+v, after %+v", before, after)
	}
}

func TestFailedInstanceCanBeRestarted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "later", "notes")
	host := start(t, supply.InFile("Work", path, ""))
	state(t, host, "Work", observe.Failed)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := host.Restart(t.Context(), "Work"); err != nil {
		t.Fatal(err)
	}
	state(t, host, "Work", observe.Ready)
	if r := supply.Of(host, "Work").Write(t.Context(), notes.Request{Number: "1", Text: "one"}); r.Outcome != notes.Accepted {
		t.Fatalf("%+v", r)
	}
}

func TestDamagedFileFailsOnce(t *testing.T) {
	path := file(t)
	if err := os.WriteFile(path, []byte("{\"request\":\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := start(t, supply.InFile("Work", path, ""))
	state(t, host, "Work", observe.Failed)
	reason := supply.Health(host, "Work").Reason
	if !strings.Contains(reason, path) || !strings.Contains(reason, "line 1") {
		t.Fatalf("reason: %s", reason)
	}
	if strings.Contains(reason, "file already closed") || strings.Count(reason, "line 1") != 1 {
		t.Fatalf("reason: %s", reason)
	}
}

// A counter says whether its instance has closed.
func TestMetricsSayWhenAnInstanceClosed(t *testing.T) {
	host := start(t, supply.InFile("Work", file(t), ""))
	if r := supply.Of(host, "Work").Write(t.Context(), notes.Request{Number: "1", Text: "one"}); r.Outcome != notes.Accepted {
		t.Fatalf("%+v", r)
	}
	find := func() observe.Sample {
		t.Helper()
		for _, sample := range host.Metrics() {
			if sample.Container == "Work" && sample.Name == "written" {
				return sample
			}
		}
		t.Fatalf("no written sample: %+v", host.Metrics())
		return observe.Sample{}
	}
	if sample := find(); sample.Count != 1 || sample.Closed {
		t.Fatalf("%+v", sample)
	}
	if err := host.Stop(t.Context(), "Work"); err != nil {
		t.Fatal(err)
	}
	if sample := find(); sample.Count != 1 || !sample.Closed {
		t.Fatalf("%+v", sample)
	}
}

// A server that answers can be reached, whatever it says.
func TestServerWithoutItsStore(t *testing.T) {
	server := start(t, supply.InFile("Server", file(t), ""))
	served := httptest.NewServer(supply.Handler(supply.Of(server, "Server")))
	t.Cleanup(served.Close)
	host := start(t, supply.FromServer("Shared", served.URL, "", every))
	state(t, host, "Shared", observe.Ready)
	if err := server.Stop(t.Context(), "Server"); err != nil {
		t.Fatal(err)
	}
	state(t, host, "Shared", observe.Failed)
	if _, err := supply.Of(host, "Shared").List(t.Context()); err == nil || errors.Is(err, notes.ErrUnreachable) {
		t.Fatal(err)
	}
}

// An answer without sense is never taken for an empty list or for an outcome.
func TestUnusableAnswers(t *testing.T) {
	for _, body := range []string{"", "null", "{}", "[]", "[{}]", "hello", `{"outcome":"accepted"}`, `{"outcome":"refused"}`, `{"outcome":"maybe","reason":"x"}`, `{"notes":[{}]}`} {
		served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		t.Cleanup(served.Close)
		host := start(t, supply.FromServer("Shared", served.URL, "", every))
		service := supply.Of(host, "Shared")
		if list, err := service.List(t.Context()); err == nil || list.Notes != nil {
			t.Errorf("%q: list %+v, %v", body, list, err)
		}
		if changes, err := service.Changes(t.Context(), 0, 0); (err == nil) != (body == "[]") || len(changes) != 0 {
			t.Errorf("%q: changes %+v, %v", body, changes, err)
		}
		if r := service.Write(t.Context(), notes.Request{Number: "1", Text: "x"}); r.Outcome != notes.Unknown || r.Reason == "" {
			t.Errorf("%q: %+v", body, r)
		}
		state(t, host, "Shared", observe.Failed)
	}
}
