package supply_test

import (
	"bytes"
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
	"github.com/internetisalie/workbench/internal/fileowner"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	every             = 20 * time.Millisecond
	testMode          = 0o600
	testHeaderTimeout = 5 * time.Second
	maxNameBytes      = 128
	seedValidLine     = `{"request":{"number":"A","text":"tea"},"note":{"id":"NOTE-1","text":"tea"}}`
	seedTail          = `{"request":`
	seedPrefix        = seedValidLine + "\n" + seedTail
)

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
	listener := listenAddr(t, listen)
	server := &http.Server{Handler: supply.Handler(supply.Of(host, "Server")), ReadHeaderTimeout: testHeaderTimeout}
	var wg sync.WaitGroup
	wg.Go(func() { _ = server.Serve(listener) })
	stop = func() {
		_ = server.Close()
		wg.Wait()
		_ = host.Close(context.Background())
	}
	t.Cleanup(stop)
	return "http://" + listener.Addr().String(), stop
}

func listenAddr(t *testing.T, addr string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

func assertHealth(t *testing.T, view observe.Node, want observe.State) {
	t.Helper()
	if view.State != want {
		t.Fatalf("%s is %s, %s; want %s", view.Name, view.State, view.Reason, want)
	}
}

func syncReady(t *testing.T, host *supply.Host, instance string) {
	t.Helper()
	if _, err := supply.Of(host, instance).List(t.Context()); err != nil {
		t.Fatalf("sync %s list: %v", instance, err)
	}
	assertHealth(t, supply.Health(host, instance), observe.Ready)
}

// Proof 7. The integration test repeats it with a server in a container.
func TestBehavior(t *testing.T) {
	address, _ := serve(t, "127.0.0.1:0", file(t))
	cases := []struct {
		name string
		row  supply.Row
	}{
		{name: "in this process", row: supply.InFile("Tested", file(t), "")},
		{name: "from a server", row: supply.FromServer("Tested", address, "", every)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runBehaviorCase(t, tc.row) })
	}
}

func runBehaviorCase(t *testing.T, row supply.Row) {
	t.Helper()
	host := start(t, row)
	service := supply.Of(host, "Tested")
	notestest.Behavior(t, service)
	assertHealth(t, supply.Health(host, "Tested"), observe.Ready)
	if err := host.Stop(t.Context(), "Tested"); err != nil {
		t.Fatal(err)
	}
	assertStoppedBehavior(t, service)
}

func assertStoppedBehavior(t *testing.T, service notes.Notes) {
	t.Helper()
	if _, err := service.List(t.Context()); !errors.Is(err, notes.ErrStopped) {
		t.Fatalf("List after Stop = %v, want %v", err, notes.ErrStopped)
	}
	if r := service.Write(t.Context(), notes.Request{Number: "1", Text: "late"}); r.Outcome != notes.Refused {
		t.Fatalf("Write after Stop = %+v, want refused", r)
	}
}

// Proof 8 without the panel. The integration test repeats it with a server in a container.
func TestLostAnswer(t *testing.T) {
	path := file(t)
	address, stop := serve(t, "127.0.0.1:0", path)
	line := notestest.NewLine(t, address)
	host := start(t, supply.InFile("Work", file(t), ""), supply.FromServer("Shared", line.URL, "", every))
	syncReady(t, host, "Shared")
	notestest.LostAnswer(t, supply.Of(host, "Shared"), line, func() {
		assertHealth(t, supply.Health(host, "Shared"), observe.Unreachable)
		assertHealth(t, supply.Health(host, "Work"), observe.Ready)
		stop()
		serve(t, address[len("http://"):], path)
	})
	assertHealth(t, supply.Health(host, "Shared"), observe.Ready)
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
	_, _ = f.WriteString(`{"request":{"number":"2"`)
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
	assertHealth(t, supply.Health(host, "Work"), observe.Ready)
}

func TestHealthAfterRestartShowsTheNewInstance(t *testing.T) {
	host := start(t, supply.InFile("Work", file(t), ""))
	assertHealth(t, supply.Health(host, "Work"), observe.Ready)
	before := supply.Health(host, "Work")
	if err := host.Restart(t.Context(), "Work"); err != nil {
		t.Fatal(err)
	}
	assertHealth(t, supply.Health(host, "Work"), observe.Ready)
	after := supply.Health(host, "Work")
	if after.Number == before.Number || after.State != observe.Ready {
		t.Fatalf("before %+v, after %+v", before, after)
	}
}

func TestFailedInstanceCanBeRestarted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "later", "notes")
	host := start(t, supply.InFile("Work", path, ""))
	assertHealth(t, supply.Health(host, "Work"), observe.Failed)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := host.Restart(t.Context(), "Work"); err != nil {
		t.Fatal(err)
	}
	assertHealth(t, supply.Health(host, "Work"), observe.Ready)
	if r := supply.Of(host, "Work").Write(t.Context(), notes.Request{Number: "1", Text: "one"}); r.Outcome != notes.Accepted {
		t.Fatalf("%+v", r)
	}
}

func TestDamagedFileFailsOnce(t *testing.T) {
	path := file(t)
	if err := os.WriteFile(path, []byte("{\"request\":\n"), testMode); err != nil {
		t.Fatal(err)
	}
	host := start(t, supply.InFile("Work", path, ""))
	assertHealth(t, supply.Health(host, "Work"), observe.Failed)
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
	syncReady(t, host, "Shared")
	if err := server.Stop(t.Context(), "Server"); err != nil {
		t.Fatal(err)
	}
	if _, err := supply.Of(host, "Shared").List(t.Context()); err == nil || errors.Is(err, notes.ErrUnreachable) {
		t.Fatal(err)
	}
	assertHealth(t, supply.Health(host, "Shared"), observe.Failed)
}

// An answer without sense is never taken for an empty list or for an outcome.
func TestUnusableAnswers(t *testing.T) {
	bodies := []string{"", "null", "{}", "[]", "[{}]", "hello", `{"outcome":"accepted"}`, `{"outcome":"refused"}`, `{"outcome":"maybe","reason":"x"}`, `{"notes":[{}]}`}
	for _, body := range bodies {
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
		assertHealth(t, supply.Health(host, "Shared"), observe.Failed)
	}
}

type failingStopper struct {
	err error
}

func (f *failingStopper) List(context.Context) (notes.List, error) { return notes.List{}, nil }
func (f *failingStopper) Changes(context.Context, notes.Position, time.Duration) ([]notes.Change, error) {
	return nil, nil
}
func (f *failingStopper) Write(context.Context, notes.Request) notes.Result {
	return notes.Result{Outcome: notes.Refused, Reason: "unused"}
}
func (f *failingStopper) Shutdown() error { return f.err }

// loom:tc LDT-065-REQ#TC-28
func TestStartAndRestartStructuralAndFaultIsolation(t *testing.T) {
	t.Run("structural row rejections", testStructuralRowRejections)
	t.Run("failed handle open joined with cleanup", testFailedHandleOpenCleanup)
	t.Run("restart stop sentinel prevents replacement", testRestartStopSentinel)
	t.Run("unreadable Work path isolates failure", testUnreadableWorkPathWithHealthyPeers)
}

func testStructuralRowRejections(t *testing.T) {
	valid := supply.InFile("Work", file(t), "")
	tests := []struct {
		name     string
		rows     []supply.Row
		wantText string
	}{
		{name: "empty instance", rows: []supply.Row{{Instance: "", Module: valid.Module}}, wantText: "row 0"},
		{name: "blank instance", rows: []supply.Row{{Instance: "   ", Module: valid.Module}}, wantText: "row 0"},
		{name: "slash in instance", rows: []supply.Row{{Instance: "a/b", Module: valid.Module}}, wantText: "a/b"},
		{name: "duplicate instance", rows: []supply.Row{valid, supply.InFile("Work", file(t), "")}, wantText: "Work"},
		{name: "nil module", rows: []supply.Row{{Instance: "Broken", Module: nil}}, wantText: "Broken"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, err := supply.Start(t.Context(), "test", nil, tt.rows...)
			if host != nil || !errors.Is(err, supply.ErrInvalidRow) || !strings.Contains(err.Error(), tt.wantText) {
				t.Fatalf("Start() = (%v, %v), want ErrInvalidRow naming %q", host, err, tt.wantText)
			}
		})
	}
}

func testFailedHandleOpenCleanup(t *testing.T) {
	cleanupErr := errors.New("partial child cleanup failed")
	workPath := file(t)
	badMod := inject.NewModule("no-offer",
		inject.Provide[*failingStopper](func() *failingStopper { return &failingStopper{err: cleanupErr} }),
		inject.Offers[*failingStopper](),
	)
	host, err := supply.Start(t.Context(), "test", nil,
		supply.InFile("Work", workPath, ""),
		supply.Row{Instance: "Broken", Module: badMod},
	)
	if host != nil || !errors.Is(err, inject.ErrMissing) || !errors.Is(err, cleanupErr) {
		t.Fatalf("Start() = (%v, %v), want ErrMissing joined with %v", host, err, cleanupErr)
	}
	if !strings.Contains(err.Error(), "Broken") {
		t.Fatalf("error %q must attribute Broken", err.Error())
	}
	assertFileLockable(t, workPath)
}

func testRestartStopSentinel(t *testing.T) {
	stopErr := errors.New("stop hook failed")
	var builds int
	mod := inject.NewModule("failing-stop",
		inject.Provide[notes.Notes](func() notes.Notes {
			builds++
			return &failingStopper{err: stopErr}
		}),
		inject.Offers[notes.Notes](),
	)
	host := start(t, supply.Row{Instance: "Work", Module: mod})
	err := host.Restart(t.Context(), "Work")
	if !errors.Is(err, stopErr) {
		t.Fatalf("Restart() = %v, want %v", err, stopErr)
	}
	if builds != 1 {
		t.Fatalf("replacement built %d times after stop failure, want 1", builds)
	}
	if _, listErr := supply.Of(host, "Work").List(t.Context()); !errors.Is(listErr, notes.ErrStopped) {
		t.Fatalf("List after failed Restart = %v, want %v", listErr, notes.ErrStopped)
	}
}

type peerProbe struct {
	instance string
	text     string
}

func testUnreadableWorkPathWithHealthyPeers(t *testing.T) {
	workPath := filepath.Join(t.TempDir(), "missing", "work.notes")
	homePath := file(t)
	sharedAddr, _ := serve(t, "127.0.0.1:0", file(t))
	host := start(t,
		supply.InFile("Work", workPath, ""),
		supply.InFile("Home", homePath, ""),
		supply.FromServer("Shared", sharedAddr, "", every),
	)
	workView := supply.Health(host, "Work")
	if workView.State != observe.Failed || !strings.Contains(workView.Reason, workPath) {
		t.Fatalf("Work health = %+v, want failed naming %s", workView, workPath)
	}
	if _, err := supply.Of(host, "Work").List(t.Context()); !errors.Is(err, notes.ErrStopped) {
		t.Fatalf("Work List = %v, want %v", err, notes.ErrStopped)
	}
	assertPeerUsable(t, host, peerProbe{instance: "Home", text: "home note"})
	assertPeerUsable(t, host, peerProbe{instance: "Shared", text: "shared note"})
}

func assertPeerUsable(t *testing.T, host *supply.Host, probe peerProbe) {
	t.Helper()
	svc := supply.Of(host, probe.instance)
	if r := svc.Write(t.Context(), notes.Request{Number: rand.Text(), Text: probe.text}); r.Outcome != notes.Accepted {
		t.Fatalf("%s Write = %+v, want accepted", probe.instance, r)
	}
	list, err := svc.List(t.Context())
	if err != nil || len(list.Notes) != 1 || list.Notes[0].Text != probe.text {
		t.Fatalf("%s List = %+v, %v", probe.instance, list, err)
	}
	assertHealth(t, supply.Health(host, probe.instance), observe.Ready)
}

// loom:tc LDT-065-REQ#TC-29
func TestLocalAliasAndExternalLockRejection(t *testing.T) {
	t.Run("all local pairs and triple aliases", testLocalAliasMatrix)
	t.Run("external lock on distinct files with tails", testExternalLockOnDistinctFiles)
}

func testLocalAliasMatrix(t *testing.T) {
	pairs := [][2]string{{"Work", "Home"}, {"Work", "Shared"}, {"Home", "Shared"}}
	kinds := []string{"identical", "dot", "symlink", "hardlink"}
	for _, pair := range pairs {
		for _, kind := range kinds {
			name := pair[0] + "-" + pair[1] + "-" + kind
			t.Run(name, func(t *testing.T) { runPairAliasCase(t, pair, kind) })
		}
	}
	t.Run("all-three-same", func(t *testing.T) { runTripleAliasCase(t) })
}

type pairAliasFixture struct {
	basePath  string
	otherPath string
	rows      []supply.Row
}

func buildPairAliasFixture(t *testing.T, pair [2]string, kind string) pairAliasFixture {
	t.Helper()
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.notes")
	otherPath := filepath.Join(dir, "other.notes")
	writeFile(t, basePath, seedPrefix)
	writeFile(t, otherPath, seedPrefix)
	paths := map[string]string{"Work": otherPath, "Home": otherPath, "Shared": otherPath}
	paths[pair[0]], paths[pair[1]] = basePath, createAlias(t, basePath, kind)
	return pairAliasFixture{
		basePath:  basePath,
		otherPath: otherPath,
		rows: []supply.Row{
			supply.InFile("Work", paths["Work"], ""),
			supply.InFile("Home", paths["Home"], ""),
			supply.InFile("Shared", paths["Shared"], ""),
		},
	}
}

func runPairAliasCase(t *testing.T, pair [2]string, kind string) {
	t.Helper()
	fix := buildPairAliasFixture(t, pair, kind)
	_, err := supply.Start(t.Context(), "test", nil, fix.rows...)
	assertConflictUnchanged(t, err, conflictExpectation{wantRow: pair[0], path: fix.basePath, wantBytes: []byte(seedPrefix)})
	assertFileUnchanged(t, fix.otherPath, []byte(seedPrefix))
}

func runTripleAliasCase(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	basePath := filepath.Join(dir, "all.notes")
	writeFile(t, basePath, seedPrefix)
	symPath := createAlias(t, basePath, "symlink")
	hardPath := createAlias(t, basePath, "hardlink")
	_, err := supply.Start(t.Context(), "test", nil,
		supply.InFile("Work", basePath, ""),
		supply.InFile("Home", symPath, ""),
		supply.InFile("Shared", hardPath, ""),
	)
	assertConflictUnchanged(t, err, conflictExpectation{wantRow: "Work", path: basePath, wantBytes: []byte(seedPrefix)})
}

func testExternalLockOnDistinctFiles(t *testing.T) {
	dir := t.TempDir()
	workPath, homePath := filepath.Join(dir, "work.notes"), filepath.Join(dir, "home.notes")
	writeFile(t, workPath, seedPrefix)
	writeFile(t, homePath, seedPrefix)
	holder := openLockedHolder(t, homePath)
	_, startErr := supply.Start(t.Context(), "test", nil,
		supply.InFile("Work", workPath, ""),
		supply.InFile("Home", homePath, ""),
	)
	assertConflictUnchanged(t, startErr, conflictExpectation{wantRow: "Home", path: homePath, wantBytes: []byte(seedPrefix)})
	assertFileUnchanged(t, workPath, []byte(seedPrefix))
	if err := holder.Close(); err != nil {
		t.Fatalf("close holder: %v", err)
	}
	verifyDistinctRecoveryAfterRelease(t, workPath, homePath)
}

func openLockedHolder(t *testing.T, path string) *os.File {
	t.Helper()
	holder, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, testMode)
	if err != nil {
		t.Fatalf("open holder: %v", err)
	}
	if err := fileowner.Lock(holder); err != nil {
		_ = holder.Close()
		t.Fatalf("lock holder: %v", err)
	}
	return holder
}

type recoveryCheck struct {
	instance string
	number   string
	text     string
}

func verifyDistinctRecoveryAfterRelease(t *testing.T, workPath, homePath string) {
	t.Helper()
	host := start(t, supply.InFile("Work", workPath, ""), supply.InFile("Home", homePath, ""))
	assertRecoveredAndIndependent(t, host, recoveryCheck{instance: "Work", number: "B", text: "work milk"})
	assertRecoveredAndIndependent(t, host, recoveryCheck{instance: "Home", number: "B", text: "home oat"})
	if err := host.Close(context.Background()); err != nil {
		t.Fatalf("close after distinct writes: %v", err)
	}
	reopened := start(t, supply.InFile("Work", workPath, ""), supply.InFile("Home", homePath, ""))
	assertFinalNotes(t, supply.Of(reopened, "Work"), []notes.Note{{ID: "NOTE-1", Text: "tea"}, {ID: "NOTE-2", Text: "work milk"}})
	assertFinalNotes(t, supply.Of(reopened, "Home"), []notes.Note{{ID: "NOTE-1", Text: "tea"}, {ID: "NOTE-2", Text: "home oat"}})
}

func assertRecoveredAndIndependent(t *testing.T, host *supply.Host, check recoveryCheck) {
	t.Helper()
	svc := supply.Of(host, check.instance)
	list, err := svc.List(t.Context())
	if err != nil || list.At != 1 || !slices.Equal(list.Notes, []notes.Note{{ID: "NOTE-1", Text: "tea"}}) {
		t.Fatalf("%s recovered list = %+v, %v", check.instance, list, err)
	}
	res := svc.Write(t.Context(), notes.Request{Number: check.number, Text: check.text})
	if res != (notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: "NOTE-2", Text: check.text}}) {
		t.Fatalf("%s write = %+v", check.instance, res)
	}
}

func assertFinalNotes(t *testing.T, svc notes.Notes, want []notes.Note) {
	t.Helper()
	list, err := svc.List(t.Context())
	if err != nil || list.At != notes.Position(len(want)) || !slices.Equal(list.Notes, want) {
		t.Fatalf("final list = %+v, %v; want %+v", list, err, want)
	}
}

// loom:tc LDT-065-REQ#TC-29a
func TestRestartRefusedWhenPathAliasedToLivePeer(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) { runRestartAliasCase(t, kind) })
	}
}

type linkSpec struct {
	target string
	kind   string
}

type fileSnapshot struct {
	path  string
	bytes []byte
}

func runRestartAliasCase(t *testing.T, kind string) {
	t.Helper()
	dir := t.TempDir()
	workPath, homePath := filepath.Join(dir, "work.notes"), filepath.Join(dir, "home.notes")
	host := start(t, supply.InFile("Work", workPath, ""), supply.InFile("Home", homePath, ""))
	if r := supply.Of(host, "Home").Write(t.Context(), notes.Request{Number: "A", Text: "tea"}); r.Outcome != notes.Accepted {
		t.Fatalf("seed Home = %+v", r)
	}
	snap := fileSnapshot{path: homePath, bytes: readBytes(t, homePath)}
	if err := host.Stop(t.Context(), "Work"); err != nil {
		t.Fatalf("Stop Work: %v", err)
	}
	repointPath(t, workPath, linkSpec{target: homePath, kind: kind})
	assertRestartAliasRefused(t, host, snap)
}

func assertRestartAliasRefused(t *testing.T, host *supply.Host, home fileSnapshot) {
	t.Helper()
	if err := host.Restart(t.Context(), "Work"); !errors.Is(err, supply.ErrFileConflict) || !strings.Contains(err.Error(), "Work") {
		t.Fatalf("Restart err = %v, want ErrFileConflict naming Work", err)
	}
	if _, listErr := supply.Of(host, "Work").List(t.Context()); !errors.Is(listErr, notes.ErrStopped) {
		t.Fatalf("Work List after refused Restart = %v, want %v", listErr, notes.ErrStopped)
	}
	if res := supply.Of(host, "Work").Write(t.Context(), notes.Request{Number: "B", Text: "no"}); res.Outcome != notes.Refused {
		t.Fatalf("Work Write after refused Restart = %+v, want refused", res)
	}
	assertHealth(t, supply.Health(host, "Work"), observe.Unknown)
	assertHealth(t, supply.Health(host, "Home"), observe.Ready)
	assertFinalNotes(t, supply.Of(host, "Home"), []notes.Note{{ID: "NOTE-1", Text: "tea"}})
	assertFileUnchanged(t, home.path, home.bytes)
}

func repointPath(t *testing.T, dst string, spec linkSpec) {
	t.Helper()
	if err := os.Remove(dst); err != nil {
		t.Fatalf("remove %s: %v", dst, err)
	}
	if spec.kind == "symlink" {
		if err := os.Symlink(spec.target, dst); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		return
	}
	if err := os.Link(spec.target, dst); err != nil {
		t.Fatalf("hard link: %v", err)
	}
}

// loom:tc LDT-065-REQ#TC-30a
func TestJournalRetainedLegacyFixture(t *testing.T) {
	copyPath := copyLegacyFixture(t)
	host := start(t, supply.InFile("Work", copyPath, ""))
	svc := supply.Of(host, "Work")
	wantNotes := []notes.Note{{ID: "NOTE-1", Text: "milk"}}
	if list, err := svc.List(t.Context()); err != nil || list.At != 2 || !slices.Equal(list.Notes, wantNotes) {
		t.Fatalf("fixture List = %+v, %v; want %+v at 2", list, err, wantNotes)
	}
	assertLegacyFixtureReplays(t, svc, wantNotes)
}

func copyLegacyFixture(t *testing.T) string {
	t.Helper()
	raw := readBytes(t, filepath.Join("testdata", "612647c0", "journal.jsonl"))
	copyPath := file(t)
	if err := os.WriteFile(copyPath, raw, testMode); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return copyPath
}

func assertLegacyFixtureReplays(t *testing.T, svc notes.Notes, wantNotes []notes.Note) {
	t.Helper()
	if r := svc.Write(t.Context(), notes.Request{Number: "A", Text: "tea"}); r != (notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: "NOTE-1", Text: "tea"}}) {
		t.Fatalf("replay A = %+v", r)
	}
	if r := svc.Write(t.Context(), notes.Request{Number: "B", ID: "NOTE-1", Text: "milk"}); r != (notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: "NOTE-1", Text: "milk"}}) {
		t.Fatalf("replay B = %+v", r)
	}
	if after, err := svc.List(t.Context()); err != nil || after.At != 2 || !slices.Equal(after.Notes, wantNotes) {
		t.Fatalf("List after replay = %+v, %v", after, err)
	}
}

type journalCase struct {
	name    string
	content []byte
	wantKey string
}

// loom:tc LDT-065-REQ#TC-30a
func TestJournalStartupFramingAndRawMatrix(t *testing.T) {
	t.Run("framing and syntax faults", func(t *testing.T) { runJournalRejectCases(t, framingRejectCases()) })
	t.Run("field and exact key faults", func(t *testing.T) { runJournalRejectCases(t, fieldRejectCases()) })
	t.Run("bounds and UTF-8 faults", func(t *testing.T) { runJournalRejectCases(t, boundAndUTF8RejectCases()) })
	t.Run("valid LF CRLF additions U+FFFD and ID replay", testJournalPositiveMatrix)
}

func runJournalRejectCases(t *testing.T, cases []journalCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assertJournalLine2Rejected(t, tc.content, tc.wantKey) })
	}
}

func line2Fixture(line2 string) []byte {
	return []byte(seedValidLine + "\n" + line2 + "\n" + seedTail)
}

func framingRejectCases() []journalCase {
	validB := `{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`
	return []journalCase{
		{name: "raw CR between keys", content: line2Fixture(`{"request":{"number":"B",` + "\r" + `"text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`)},
		{name: "doubled CR before LF", content: line2Fixture(validB + "\r\r")},
		{name: "bare CR only in tail", content: []byte(seedValidLine + "\n" + seedTail + "\r")},
		{name: "malformed JSON", content: line2Fixture(`{"request":`)},
		{name: "empty line", content: line2Fixture("")},
		{name: "spaces line", content: line2Fixture("   \t ")},
		{name: "array line", content: line2Fixture("[]")},
		{name: "null line", content: line2Fixture("null")},
		{name: "empty object", content: line2Fixture("{}"), wantKey: "request"},
		{name: "second JSON object", content: line2Fixture(validB + validB)},
		{name: "trailing junk", content: line2Fixture(validB + " junk")},
	}
}

func fieldRejectCases() []journalCase {
	return append(requestFieldRejectCases(), noteFieldRejectCases()...)
}

func requestFieldRejectCases() []journalCase {
	return []journalCase{
		{name: "missing request", content: line2Fixture(`{"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request"},
		{name: "null request", content: line2Fixture(`{"request":null,"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request"},
		{name: "mistyped request", content: line2Fixture(`{"request":[],"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request"},
		{name: "case variant Request", content: line2Fixture(`{"Request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request"},
		{name: "missing request.number", content: line2Fixture(`{"request":{"text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.number"},
		{name: "null request.number", content: line2Fixture(`{"request":{"number":null,"text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.number"},
		{name: "empty request.number", content: line2Fixture(`{"request":{"number":"","text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.number"},
		{name: "mistyped request.number", content: line2Fixture(`{"request":{"number":1,"text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.number"},
		{name: "case variant request.Number", content: line2Fixture(`{"request":{"Number":"B","text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.number"},
		{name: "missing request.text", content: line2Fixture(`{"request":{"number":"B"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.text"},
		{name: "null request.text", content: line2Fixture(`{"request":{"number":"B","text":null},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.text"},
		{name: "empty request.text", content: line2Fixture(`{"request":{"number":"B","text":""},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.text"},
		{name: "mistyped request.text", content: line2Fixture(`{"request":{"number":"B","text":true},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.text"},
		{name: "case variant request.Text", content: line2Fixture(`{"request":{"number":"B","Text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.text"},
		{name: "mistyped request.id", content: line2Fixture(`{"request":{"number":"B","id":42,"text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.id"},
	}
}

func noteFieldRejectCases() []journalCase {
	return []journalCase{
		{name: "missing note", content: line2Fixture(`{"request":{"number":"B","text":"milk"}}`), wantKey: "note"},
		{name: "null note", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":null}`), wantKey: "note"},
		{name: "mistyped note", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":123}`), wantKey: "note"},
		{name: "case variant Note", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"Note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "note"},
		{name: "missing note.id", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"text":"milk"}}`), wantKey: "note.id"},
		{name: "null note.id", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":null,"text":"milk"}}`), wantKey: "note.id"},
		{name: "empty note.id", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"","text":"milk"}}`), wantKey: "note.id"},
		{name: "mistyped note.id", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":9,"text":"milk"}}`), wantKey: "note.id"},
		{name: "case variant note.ID", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"ID":"NOTE-2","text":"milk"}}`), wantKey: "note.id"},
		{name: "missing note.text", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2"}}`), wantKey: "note.text"},
		{name: "null note.text", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","text":null}}`), wantKey: "note.text"},
		{name: "empty note.text", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","text":""}}`), wantKey: "note.text"},
		{name: "mistyped note.text", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","text":[]}}`), wantKey: "note.text"},
		{name: "case variant note.Text", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","Text":"milk"}}`), wantKey: "note.text"},
	}
}

func boundAndUTF8RejectCases() []journalCase {
	overName := strings.Repeat("n", maxNameBytes+1)
	overText := strings.Repeat("t", notes.MaxText+1)
	badReqText := append([]byte(seedValidLine+"\n"+`{"request":{"number":"B","text":"mi`), 0xff)
	badReqText = append(badReqText, []byte(`lk"},"note":{"id":"NOTE-2","text":"milk"}}`+"\n"+seedTail)...)
	badNoteText := append([]byte(seedValidLine+"\n"+`{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","text":"mi`), 0xff)
	badNoteText = append(badNoteText, []byte(`lk"}}`+"\n"+seedTail)...)
	return []journalCase{
		{name: "request.number 129 bytes", content: line2Fixture(`{"request":{"number":"` + overName + `","text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.number"},
		{name: "request.id 129 bytes", content: line2Fixture(`{"request":{"number":"B","id":"` + overName + `","text":"milk"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.id"},
		{name: "request.text 65537 bytes", content: line2Fixture(`{"request":{"number":"B","text":"` + overText + `"},"note":{"id":"NOTE-2","text":"milk"}}`), wantKey: "request.text"},
		{name: "note.id 129 bytes", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"` + overName + `","text":"milk"}}`), wantKey: "note.id"},
		{name: "note.text 65537 bytes", content: line2Fixture(`{"request":{"number":"B","text":"milk"},"note":{"id":"NOTE-2","text":"` + overText + `"}}`), wantKey: "note.text"},
		{name: "raw 0xff in request.text", content: badReqText},
		{name: "raw 0xff in note.text", content: badNoteText},
	}
}

func assertJournalLine2Rejected(t *testing.T, raw []byte, wantKey string) {
	t.Helper()
	path := file(t)
	if err := os.WriteFile(path, raw, testMode); err != nil {
		t.Fatalf("write journal: %v", err)
	}
	host := start(t, supply.InFile("Work", path, ""))
	view := supply.Health(host, "Work")
	if view.State != observe.Failed {
		t.Fatalf("Work state = %s, want failed", view.State)
	}
	if !strings.Contains(view.Reason, path) || !strings.Contains(view.Reason, "line 2") {
		t.Fatalf("reason %q must name path %q and line 2", view.Reason, path)
	}
	if wantKey != "" && !strings.Contains(view.Reason, wantKey) {
		t.Fatalf("reason %q must name offending key %q", view.Reason, wantKey)
	}
	if _, err := supply.Of(host, "Work").List(t.Context()); !errors.Is(err, notes.ErrStopped) {
		t.Fatalf("failed journal published list: %v", err)
	}
	assertFileUnchanged(t, path, raw)
}

func testJournalPositiveMatrix(t *testing.T) {
	t.Run("CRLF extra members escaped CR and ID ignored on replay", testCRLFAndOptionalIDReplay)
	t.Run("max boundary lengths and null optional ID", testJournalMaxBoundsAndNullID)
	t.Run("valid U+FFFD preserved in both text fields", testJournalValidReplacementRune)
}

func testCRLFAndOptionalIDReplay(t *testing.T) {
	path := file(t)
	line2 := `{"extra":1,"Request":{"number":"X"},"request":{"number":"B","Number":"X","ID":"NOTE-1","text":"mi\rlk","Text":"X","added":true},"Note":{},"note":{"id":"NOTE-2","ID":"X","text":"mi\rlk","Text":"X"}}`
	writeFile(t, path, seedValidLine+"\r\n"+line2+"\r\n"+seedTail)
	host := start(t, supply.InFile("Work", path, ""))
	svc := supply.Of(host, "Work")
	assertFinalNotes(t, svc, []notes.Note{{ID: "NOTE-1", Text: "tea"}, {ID: "NOTE-2", Text: "mi\rlk"}})
	if res := svc.Write(t.Context(), notes.Request{Number: "B", Text: "mi\rlk"}); res != (notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: "NOTE-2", Text: "mi\rlk"}}) {
		t.Fatalf("replay B without ID = %+v, want accepted NOTE-2", res)
	}
	assertFileUnchanged(t, path, []byte(seedValidLine+"\r\n"+line2+"\r\n"))
}

func testJournalMaxBoundsAndNullID(t *testing.T) {
	path := file(t)
	maxName := strings.Repeat("a", maxNameBytes)
	maxText := strings.Repeat("b", notes.MaxText)
	writeFile(t, path, maxBoundsJournal(maxName, maxText))
	host := start(t, supply.InFile("Work", path, ""))
	assertFinalNotes(t, supply.Of(host, "Work"), []notes.Note{{ID: maxName, Text: maxText}, {ID: "NOTE-2", Text: "ok"}})
}

func maxBoundsJournal(maxName, maxText string) string {
	line1 := `{"request":{"number":"` + maxName + `","id":null,"text":"` + maxText + `"},"note":{"id":"` + maxName + `","text":"` + maxText + `"}}` + "\n"
	line2 := `{"request":{"number":"B","id":"","text":"ok"},"note":{"id":"NOTE-2","text":"ok"}}` + "\n"
	return line1 + line2
}

func testJournalValidReplacementRune(t *testing.T) {
	path := file(t)
	text := "mi\xef\xbf\xbdlk"
	line2 := `{"request":{"number":"B","text":"` + text + `"},"note":{"id":"NOTE-2","text":"` + text + `"}}`
	writeFile(t, path, seedValidLine+"\n"+line2+"\n"+seedTail)
	host := start(t, supply.InFile("Work", path, ""))
	assertFinalNotes(t, supply.Of(host, "Work"), []notes.Note{{ID: "NOTE-1", Text: "tea"}, {ID: "NOTE-2", Text: text}})
}

func createAlias(t *testing.T, target, kind string) string {
	t.Helper()
	dir := filepath.Dir(target)
	switch kind {
	case "identical":
		return target
	case "dot":
		return filepath.Join(dir, ".", filepath.Base(target))
	case "symlink":
		p := filepath.Join(dir, "sym-"+filepath.Base(target))
		if err := os.Symlink(target, p); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		return p
	default:
		p := filepath.Join(dir, "hard-"+filepath.Base(target))
		if err := os.Link(target, p); err != nil {
			t.Fatalf("hard link: %v", err)
		}
		return p
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), testMode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func assertFileUnchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	if got := readBytes(t, path); !bytes.Equal(got, want) {
		t.Fatalf("file %s bytes changed:\ngot:  %q\nwant: %q", path, got, want)
	}
}

type conflictExpectation struct {
	wantRow   string
	path      string
	wantBytes []byte
}

func assertConflictUnchanged(t *testing.T, err error, want conflictExpectation) {
	t.Helper()
	if !errors.Is(err, supply.ErrFileConflict) || !strings.Contains(err.Error(), want.wantRow) {
		t.Fatalf("Start err = %v, want ErrFileConflict naming %q", err, want.wantRow)
	}
	assertFileUnchanged(t, want.path, want.wantBytes)
}

func assertFileLockable(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, testMode)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if err := fileowner.Lock(f); err != nil {
		_ = f.Close()
		t.Fatalf("lock %s after cleanup: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}
