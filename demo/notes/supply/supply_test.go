package supply_test

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/database"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notebooks"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	// rarely is how often the client looks for its server by itself: once, when it starts.
	// What its health says then follows from the calls of the test.
	rarely = time.Hour
	// retry is how soon Follow tries again.
	retry = 20 * time.Millisecond
	// hung only fails a test that would not end.
	hung = 20 * time.Second
)

// server is a notes server in this process, on a notebook of a database in a file.
type server struct {
	url   string
	book  notes.Notes // of the server itself, which no line cuts
	owner *database.Owner
	http  *httptest.Server
}

// serve starts a server that listens at address.
func serve(t *testing.T, address, path string, wrap func(http.Handler) http.Handler) server {
	t.Helper()
	owner, api := store(t, path)
	book := api.Book("shared")
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	served := httptest.NewUnstartedServer(wrap(supply.Handler(book)))
	if err := served.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	served.Listener = listener
	served.Start()
	s := server{url: served.URL, book: book, owner: owner, http: served}
	t.Cleanup(func() { s.stop(t) })
	return s
}

// store opens the notebooks in the database at path.
func store(t *testing.T, path string) (*database.Owner, *notebooks.API) {
	t.Helper()
	owner, err := database.New(database.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdown(t, owner) })
	access, err := database.Borrow(owner)
	if err != nil {
		t.Fatal(err)
	}
	api, err := notebooks.New(access)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.StartupContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return owner, api
}

// shutdown closes a database. Closing it again does nothing.
func shutdown(t *testing.T, owner *database.Owner) {
	t.Helper()
	if err := owner.Shutdown(); err != nil {
		t.Error(err)
	}
}

// stop ends the server. It can be called again.
func (s server) stop(t *testing.T) {
	t.Helper()
	s.http.CloseClientConnections()
	s.http.Close()
	shutdown(t, s.owner)
}

func plain(h http.Handler) http.Handler { return h }

func file(t *testing.T) string { return filepath.Join(t.TempDir(), "notes.db") }

// client is what a test has of a running component for a server.
type client struct {
	notes notes.Notes
	child *inject.Container
	state func() observe.Node
}

// connected runs a container with a FromServer child for the server at address, and calls
// test while the child runs.
func connected(t *testing.T, address string, test func(context.Context, client)) {
	t.Helper()
	observer := observe.New(nil)
	defer func() {
		if err := observer.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	app, err := inject.NewContainer("test", observer.NewModule(),
		inject.Child("server", observer.NewModule(), supply.FromServer(address, rarely)))
	if err != nil {
		t.Fatal(err)
	}
	type children struct {
		Server *inject.Handle[notes.Notes] `inject:"server"`
	}
	err = app.Run(t.Context(), inject.Command{Name: "test", Run: func(ctx context.Context, c children) error {
		test(ctx, client{
			notes: supply.Of(c.Server, func(n notes.Notes) notes.Notes { return n }),
			child: app.Children()[0],
			state: func() observe.Node { return supply.Health(observer, app, "server") },
		})
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func requireState(t *testing.T, c client, want observe.State) {
	t.Helper()
	if view := c.state(); view.State != want {
		t.Fatalf("the child is %s, %s; want %s", view.State, view.Reason, want)
	}
}

// Proof 7. The integration test repeats it with a server in a container.
func TestBehavior(t *testing.T) {
	waits := make(chan struct{}, 1) // the server has the request that waits
	served := serve(t, "127.0.0.1:0", file(t), func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("wait") == time.Minute.String() {
				waits <- struct{}{}
			}
			next.ServeHTTP(w, r)
		})
	})
	connected(t, served.url, func(ctx context.Context, c client) {
		notestest.Behavior(t, c.notes)
		requireState(t, c, observe.Ready)
		requireStopped(t, c, waits)
	})
}

// requireStopped closes the child while a call waits, and checks what the calls say.
func requireStopped(t *testing.T, c client, waits <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hung)
	defer cancel()
	list, err := c.notes.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	var asking sync.WaitGroup
	defer asking.Wait()
	asking.Go(func() {
		_, err := c.notes.Changes(ctx, list.At, time.Minute)
		waiting <- err
	})
	<-waits
	if err := c.child.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-waiting; err == nil || ctx.Err() != nil {
		t.Fatalf("waiting for changes ended with %v", err)
	}
	if _, err := c.notes.List(ctx); !errors.Is(err, notes.ErrStopped) {
		t.Fatal(err)
	}
	if r := c.notes.Write(ctx, notes.Request{Number: "1", Text: "late"}); r.Outcome != notes.Refused {
		t.Fatalf("%+v", r)
	}
}

// Proof 8 without the panel. The integration test repeats it with a server in a container.
func TestLostAnswer(t *testing.T) {
	path := file(t)
	served := serve(t, "127.0.0.1:0", path, plain)
	line := notestest.NewLine(t, served.url)
	connected(t, line.URL, func(ctx context.Context, c client) {
		if _, err := c.notes.List(ctx); err != nil {
			t.Fatal(err)
		}
		requireState(t, c, observe.Ready)
		notestest.LostAnswer(t, notestest.Lossy{Service: c.notes, Line: line, Restart: func() {
			requireState(t, c, observe.Unreachable)
			served.stop(t)
			serve(t, strings.TrimPrefix(served.url, "http://"), path, plain)
		}})
		requireState(t, c, observe.Ready)
	})
}

// Changes that happen while the line is cut arrive once it is back.
func TestReconnectMissesNothing(t *testing.T) {
	served := serve(t, "127.0.0.1:0", file(t), plain)
	line := notestest.NewLine(t, served.url)
	connected(t, line.URL, func(ctx context.Context, c client) {
		ctx, cancel := context.WithTimeout(ctx, hung)
		next, ended := following(ctx, t, c.notes)
		defer ended()
		defer cancel()
		next(func(now notes.Following) bool { return now.Known && now.Err == nil })
		line.Cut()
		next(func(now notes.Following) bool { return now.Known && now.Err != nil })
		for _, text := range []string{"a", "b"} {
			if r := served.book.Write(ctx, notes.Request{Number: rand.Text(), Text: text}); r.Outcome != notes.Accepted {
				t.Fatalf("%+v", r)
			}
		}
		line.Restore()
		now := next(func(now notes.Following) bool { return now.Err == nil })
		if want := []notes.Note{{ID: "NOTE-1", Text: "a"}, {ID: "NOTE-2", Text: "b"}}; !slices.Equal(now.List.Notes, want) {
			t.Fatalf("%+v", now)
		}
	})
}

// following follows the notes of service until ctx ends. next returns the first state that
// is ok, and ended returns once Follow has returned.
func following(ctx context.Context, t *testing.T, service notes.Notes) (next func(func(notes.Following) bool) notes.Following, ended func()) {
	seen := make(chan notes.Following)
	var follow sync.WaitGroup
	follow.Go(func() {
		notes.Follow(ctx, service, retry, func(now notes.Following) {
			select {
			case seen <- now:
			case <-ctx.Done():
			}
		})
	})
	next = func(ok func(notes.Following) bool) notes.Following {
		t.Helper()
		for {
			select {
			case now := <-seen:
				if ok(now) {
					return now
				}
			case <-ctx.Done():
				t.Fatal("nothing seen")
			}
		}
	}
	return next, follow.Wait
}

// A server that answers can be reached, whatever it says.
func TestServerWithoutItsStore(t *testing.T) {
	served := serve(t, "127.0.0.1:0", file(t), plain)
	connected(t, served.url, func(ctx context.Context, c client) {
		if _, err := c.notes.List(ctx); err != nil {
			t.Fatal(err)
		}
		requireState(t, c, observe.Ready)
		shutdown(t, served.owner)
		if _, err := c.notes.List(ctx); err == nil || errors.Is(err, notes.ErrUnreachable) {
			t.Fatal(err)
		}
		requireState(t, c, observe.Failed)
	})
}

// answering runs a server that answers everything with one status and body.
func answering(t *testing.T, status int, body string) (address string) {
	t.Helper()
	served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(served.Close)
	return served.URL
}

type unusable struct {
	status int
	body   string
}

// unusableAnswers returns what no operation can use, but for the empty list of changes.
func unusableAnswers() []unusable {
	answers := []unusable{{status: http.StatusInternalServerError, body: "broken"}}
	for _, body := range []string{
		"", "null", "{}", "[]", "[{}]", "hello", `{"outcome":"accepted"}`, `{"outcome":"refused"}`,
		`{"outcome":"maybe","reason":"x"}`, `{"notes":[{}]}`,
		`{"notes":[{"id":"NOTE-1","text":"a"}],"at":1`, // broken JSON
		`{"notes":[{"id":"NOTE-1","text":"a"},{"id":"NOTE-2"}],"at":2}`,
		`[{"at":1,"note":{"id":"NOTE-1","text":"a"}},{"at":2,"note":{"id":"NOTE-2"}}]`,
		`{"outcome":"accepted","note":{"id":"NOTE-1"}}`,
		`[{"at":1,"note":{"id":"NOTE-1","text":"a"}},{"at":3,"note":{"id":"NOTE-2","text":"b"}}]`, // a gap
	} {
		answers = append(answers, unusable{status: http.StatusOK, body: body})
	}
	return answers
}

func requireNoList(t *testing.T, service notes.Notes, given unusable) {
	t.Helper()
	if list, err := service.List(t.Context()); err == nil || list.Notes != nil || list.At != 0 {
		t.Errorf("%d %q: list %+v, %v", given.status, given.body, list, err)
	}
}

func requireNoChanges(t *testing.T, service notes.Notes, given unusable) {
	t.Helper()
	none := given.status == http.StatusOK && given.body == "[]" // no change is an answer
	changes, err := service.Changes(t.Context(), 0, 0)
	if (err == nil) != none || len(changes) != 0 || (changes != nil) != none {
		t.Errorf("%d %q: changes %+v, %v", given.status, given.body, changes, err)
	}
}

func requireUnknownWrite(t *testing.T, service notes.Notes, given unusable) {
	t.Helper()
	r := service.Write(t.Context(), notes.Request{Number: "1", Text: "x"})
	if r.Outcome != notes.Unknown || r.Reason == "" || r.Note != (notes.Note{}) {
		t.Errorf("%d %q: write %+v", given.status, given.body, r)
	}
}

// An answer without sense is never taken for an empty list or for an outcome.
func TestUnusableAnswers(t *testing.T) {
	for _, given := range unusableAnswers() {
		connected(t, answering(t, given.status, given.body), func(_ context.Context, c client) {
			requireNoList(t, c.notes, given)
			requireNoChanges(t, c.notes, given)
			requireUnknownWrite(t, c.notes, given)
			requireState(t, c, observe.Failed)
		})
	}
}

func TestPositionNoLongerKept(t *testing.T) {
	served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/notes/changes" {
			w.WriteHeader(http.StatusGone)
			return
		}
		_, _ = io.WriteString(w, `{"notes":[],"at":0}`)
	}))
	t.Cleanup(served.Close)
	connected(t, served.URL, func(ctx context.Context, c client) {
		changes, err := c.notes.Changes(ctx, 0, 0)
		if !errors.Is(err, notes.ErrTooOld) || errors.Is(err, notes.ErrUnreachable) || changes != nil {
			t.Fatalf("changes %+v, %v", changes, err)
		}
		requireState(t, c, observe.Ready)
	})
}
