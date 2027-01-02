package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/database"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notebooks"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"golang.org/x/image/font/gofont/goregular"
)

const (
	every = 20 * time.Millisecond
	// hung only fails a test that would not end.
	hung = 20 * time.Second
)

// demo is the demo under test: its command line, and what stands in for the toolkit.
type demo struct {
	args    []string
	options gowakutest.Options
	stderr  io.Writer
	// after fires once closing has taken too long. It is called when closing begins.
	after func(time.Duration) <-chan time.Time
}

// opened is the open window of a running demo.
type opened struct {
	*gowakutest.Tester
	view view
	app  gowaku.App
	quit <-chan struct{} // closes once the demo asks for the window to close
}

// program returns the demo with a window that drive uses, and that closes when it returns.
func (d demo) program(t *testing.T, drive func(opened)) program {
	quit := make(chan struct{})
	var once sync.Once
	p := program{
		stdout: io.Discard, stderr: d.stderr, every: every,
		quit:  func() { once.Do(func() { close(quit) }) },
		after: d.after,
		window: func(v view, app gowaku.App) error {
			options := d.options
			options.Width, options.Height, options.Fonts = 1200, 760, [][]byte{goregular.TTF}
			drive(opened{Tester: gowakutest.New(t, app.Home, options), view: v, app: app, quit: quit})
			app.OnClose() // as the toolkit does
			return nil
		},
	}
	if p.stderr == nil {
		p.stderr = io.Discard
	}
	if p.after == nil {
		p.after = func(time.Duration) <-chan time.Time { return nil }
	}
	return p
}

// run runs the demo, and calls drive while its window is open. It returns what the demo
// would report.
func (d demo) run(t *testing.T, drive func(opened)) error {
	t.Helper()
	called := false
	err := d.program(t, func(o opened) {
		called = true
		drive(o)
	}).run(t.Context(), d.args)
	if !called {
		t.Fatalf("the demo showed no window: %v", err)
	}
	return err
}

// notes returns the notes of an instance as the window has them.
func (o opened) notes(t *testing.T, instance string) notes.Notes {
	t.Helper()
	for _, in := range o.view.instances {
		if in.name == instance {
			return in.notes
		}
	}
	t.Fatalf("no instance %q", instance)
	return nil
}

func wait(tt *gowakutest.Tester, part string, want bool) {
	tt.WaitUntil(func() bool {
		_, ok := tt.FindFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, part) })
		return ok == want
	}, hung)
}

func list(t *testing.T, service notes.Notes) notes.List {
	t.Helper()
	l, err := service.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// texts are those of the notes of service.
func texts(t *testing.T, service notes.Notes) (all []string) {
	t.Helper()
	for _, note := range list(t, service).Notes {
		all = append(all, note.Text)
	}
	return all
}

func write(t *testing.T, service notes.Notes, request notes.Request) {
	t.Helper()
	if r := service.Write(t.Context(), request); r.Outcome != notes.Accepted {
		t.Fatalf("%+v", r)
	}
}

func databaseFile(t *testing.T) string { return filepath.Join(t.TempDir(), "notes.db") }

// stored opens the notebooks in the database at path, as a server of its own has them.
func stored(t *testing.T, path, book string) notes.Notes {
	t.Helper()
	owner, err := database.New(database.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Shutdown(); err != nil {
			t.Error(err)
		}
	})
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
	return api.Book(book)
}

// serving returns the notes of a server in this process.
func serving(t *testing.T) notes.Notes { return stored(t, databaseFile(t), "shared") }

// served runs an HTTP server until the test ends.
func served(t *testing.T, handler http.Handler) (address string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	return server.URL
}

// onAServer are the arguments for a demo with its own database and Shared at address.
func onAServer(t *testing.T, address string) []string {
	return []string{"--db", databaseFile(t), "--shared", address}
}

// counting counts the writes of a text that reach the server.
func counting(next http.Handler, text string, asked *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			if bytes.Contains(body, []byte(`"`+text+`"`)) {
				asked.Add(1)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		next.ServeHTTP(w, r)
	})
}

// Proof 8 with the panel.
func TestLostAnswerInTheWindow(t *testing.T) {
	server := serving(t)
	var asked atomic.Int32
	line := notestest.NewLine(t, served(t, counting(supply.Handler(server), "second", &asked)))
	path := databaseFile(t)
	err := demo{args: []string{"--db", path, "--shared", line.URL}}.run(t, func(tt opened) {
		add := func(text string) {
			tt.Tap("New note")
			tt.Type(text)
			tt.Tap("Add note")
		}

		tt.Tap("Shared")
		wait(tt.Tester, "There are no notes.", true)
		add("first")
		wait(tt.Tester, "NOTE-1 first", true)
		wait(tt.Tester, "waiting for an answer", false)
		wait(tt.Tester, "Dismiss", false)

		line.LoseNextAnswer()
		add("second")
		wait(tt.Tester, "It is not known whether", true)
		wait(tt.Tester, "Shared is unreachable", true)
		wait(tt.Tester, "shared/connection", false)
		tt.Tap("Details")
		wait(tt.Tester, "shared/connection", true)
		tt.Tap("Hide details")
		wait(tt.Tester, "shared/connection", false)
		wait(tt.Tester, "This list may be old.", true)
		wait(tt.Tester, "NOTE-1 first", true)
		if n := notestest.Count(list(t, server), "second"); n != 1 {
			t.Fatalf("the server has it %d times", n)
		}
		if n := len(list(t, tt.notes(t, work)).Notes) + len(list(t, tt.notes(t, home)).Notes); n != 0 {
			t.Fatalf("%d notes elsewhere", n)
		}
		write(t, server, notes.Request{Number: "on the server", Text: "milk"}) // while the line is cut
		tt.Tap("Close Shared")
		tt.Tap("Work")
		wait(tt.Tester, "Work is ", false)
		add("elsewhere")
		wait(tt.Tester, "NOTE-1 elsewhere", true)
		tt.Tap("Close Work")

		tt.Tap("Shared")
		tt.Tap("Ask again")
		wait(tt.Tester, "waiting for an answer", false)
		wait(tt.Tester, "It is not known whether", true)
		wait(tt.Tester, "NOTE-3 milk", false)

		wait(tt.Tester, "It is not known whether this was done.", true)
		line.Restore()
		wait(tt.Tester, "NOTE-2 second", true)
		wait(tt.Tester, "NOTE-3 milk", true)
		wait(tt.Tester, "Shared is ", false)
		wait(tt.Tester, "This list may be old.", false)
		wait(tt.Tester, "It is not known whether", true) // nobody asked again
		if n := asked.Load(); n != 1 {
			t.Fatalf("the server was asked %d times before the user asked again", n)
		}
		tt.Tap("Ask again")
		wait(tt.Tester, "waiting for an answer", false)
		tt.Tap("Dismiss") // of the accepted row, which the opening that asked did not show
		wait(tt.Tester, "Dismiss", false)
		if n, asks := notestest.Count(list(t, server), "second"), asked.Load(); n != 1 || asks != 2 {
			t.Fatalf("stored %d times after %d asks", n, asks)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(t, stored(t, path, "shared")); got != nil {
		t.Fatalf("the local database has notes of Shared: %q", got)
	}
	if got := texts(t, stored(t, path, "work")); !slices.Equal(got, []string{"elsewhere"}) {
		t.Fatalf("Work has %q", got)
	}
}

// Saved stays below the field until the text changes, here or by another writer.
func TestSavedStaysInTheWindow(t *testing.T) {
	server := serving(t)
	err := demo{args: onAServer(t, served(t, supply.Handler(server)))}.run(t, func(tt opened) {
		for instance, store := range map[string]notes.Notes{work: tt.notes(t, work), shared: server} {
			t.Run(instance, func(t *testing.T) {
				put := func(number, id, text string) {
					t.Helper()
					write(t, store, notes.Request{Number: number, ID: id, Text: text})
				}
				put("1", "", "one")
				tt.Tap(instance)
				wait(tt.Tester, "NOTE-1 one", true)
				tt.Tap("NOTE-1 one")
				tt.Tap("Text of NOTE-1")
				tt.Key(input.KeyEnd, input.ModControl)
				tt.Type("!")
				wait(tt.Tester, "NOTE-1 one!", true)
				put("2", "", "two")
				wait(tt.Tester, "NOTE-2 two", true)
				wait(tt.Tester, "Saving…", false)
				if _, ok := tt.Find("Saved"); !ok {
					t.Fatalf("the saved note does not say so after a later list\n%s", tt.Dump())
				}
				put("3", "NOTE-1", "theirs")
				wait(tt.Tester, "NOTE-1 theirs", true)
				if _, ok := tt.Find("Saved"); ok {
					t.Fatal("the text of another writer is called saved")
				}
				tt.Tap("Close " + instance)
			})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Nine unknown outcomes leave the list and the form their room. With DEMO_MANY_PICTURE set,
// it writes a picture to that file.
func TestManyUnknownOutcomes(t *testing.T) {
	line := notestest.NewLine(t, served(t, supply.Handler(serving(t))))
	options := gowakutest.Options{}
	picture := os.Getenv("DEMO_MANY_PICTURE")
	if picture != "" {
		options.Scale = 2
	}
	err := demo{args: onAServer(t, line.URL), options: options}.run(t, func(tt opened) {
		outcomes := func() int { return len(tt.FindAll("Dismiss")) }
		add := func(text string) {
			tt.Tap("New note")
			tt.Type(text)
			tt.Tap("Add note")
			wait(tt.Tester, "waiting for an answer", false)
		}
		tt.Tap("Shared")
		wait(tt.Tester, "There are no notes.", true)
		add("first")
		wait(tt.Tester, "NOTE-1 first", true)
		line.LoseNextAnswer()
		const many = 9
		for i := range many {
			add(fmt.Sprintf("lost %d", i+1))
		}
		wait(tt.Tester, "Shared is unreachable", true)
		if n := outcomes(); n != many {
			t.Fatalf("%d outcomes", n)
		}
		if picture != "" {
			tt.SaveScreenshot(picture)
		}

		rect := func(role semantics.Role, label string) geom.Rect {
			t.Helper()
			n, ok := tt.FindRole(role, label)
			if !ok {
				t.Fatalf("no %q\n%s", label, tt.Dump())
			}
			return n.Rect
		}
		requests, button := rect(semantics.RoleGroup, "Requests"), rect(semantics.RoleButton, "Add note")
		row, field := rect(semantics.RoleListItem, "NOTE-1 first"), rect(semantics.RoleTextField, "New note")
		if requests.Y+requests.H > 760 || button.Y+button.H > requests.Y || field.Y+field.H > button.Y || field.Y-row.Y < 100 {
			t.Fatalf("list from %v, field %v, button %v, requests %v", row, field, button, requests)
		}
		all := tt.FindAll("Dismiss")
		if !requests.Contains(all[many-1].Rect.Center()) {
			t.Fatal("the newest outcome is not in view")
		}
		tt.Tap("NOTE-1 first") // fails if it is covered
		tt.Tap("Text of NOTE-1")
		tt.Tap("New note")
		for _, warning := range tt.Warnings() {
			t.Error(warning)
		}

		tt.ScrollAt(rect(semantics.RoleGroup, "Requests").Center(), 0, 100, 0)
		tt.Tap("Dismiss") // the first
		wait(tt.Tester, "Add “lost 1”", false)
		tt.ScrollAt(rect(semantics.RoleGroup, "Requests").Center(), 0, -100, 0)
		for left := many - 1; left > 0; left-- { // from the last
			all := tt.FindAll("Dismiss")
			at := all[len(all)-1].Rect.Center()
			if !rect(semantics.RoleGroup, "Requests").Contains(at) {
				t.Fatalf("the last of %d outcomes is out of reach", left)
			}
			tt.TapAt(at)
			if n := outcomes(); n != left-1 {
				t.Fatalf("%d outcomes, want %d", n, left-1)
			}
		}
		if _, ok := tt.Find("Requests"); ok {
			t.Fatal("an empty list of requests is left")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

// earlierNotes is a notes file as an earlier version of the demo kept it.
const earlierNotes = `{"request":{"number":"1","text":"Water the plants"},"note":{"id":"NOTE-1","text":"Water the plants"}}
{"request":{"number":"2","text":"Call the bank"},"note":{"id":"NOTE-2","text":"Call the bank"}}
`

// A database that does not open is shown in the panels of its notes, which refuse, and the
// server's notes work. The file is left as it is.
func TestFailedStoreInTheWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.notes")
	if err := os.WriteFile(path, []byte(earlierNotes), 0o600); err != nil {
		t.Fatal(err)
	}
	server := serving(t)
	args := []string{"--db", path, "--shared", served(t, supply.Handler(server))}
	err := demo{args: args}.run(t, func(tt opened) {
		for i, instance := range []string{work, home} {
			tt.Key(input.Key1+input.KeyCode(i), input.ModControl)
			wait(tt.Tester, instance+" is failed", true)
			tt.Tap("Details")
			wait(tt.Tester, "file is not a database", true)
			tt.Tap("New note")
			tt.Type("lost")
			tt.Tap("Add note")
			wait(tt.Tester, "refused: the notes service is not running", true)
			tt.Tap("Dismiss")
			tt.Tap("Close " + instance)
		}
		tt.Key(input.Key3, input.ModControl)
		wait(tt.Tester, "There are no notes.", true)
		tt.Tap("New note")
		tt.Type("kept")
		tt.Tap("Add note")
		wait(tt.Tester, "NOTE-1 kept", true)
		wait(tt.Tester, "Shared is ", false)
		for _, warning := range tt.Warnings() {
			t.Error(warning)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(t, server); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("the server has %q", got)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != earlierNotes {
		t.Fatalf("the file has changed: %q, %v", got, err)
	}
}

// The links with the real components, and the script from a file.
func TestLinksInTheWindow(t *testing.T) {
	script := filepath.Join(t.TempDir(), "links.lua")
	args := []string{"--db", databaseFile(t), "--shared", "local", "--script", script}
	err := demo{args: args}.run(t, func(tt opened) {
		for _, instance := range []string{work, home} {
			write(t, tt.notes(t, instance), notes.Request{Number: "1", Text: "first in " + instance + ", not NOTE-2"})
		}
		followLinks(t, tt, script)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// links is the window of a demo while its links are followed.
type links struct{ opened }

func (l links) command(name string) {
	l.Key(input.KeyP, input.ModControl|input.ModShift)
	l.Type(name)
	l.Key(input.KeyEnter, 0)
}

// tap follows the link with that label, once it is there.
func (l links) tap(label string) {
	l.WaitUntil(func() bool { _, ok := l.FindRole(semantics.RoleLink, label); return ok }, hung)
	n, _ := l.FindRole(semantics.RoleLink, label)
	l.TapAt(n.Rect.Center())
}

// read waits until the links have read both notes.
func (l links) read() {
	l.WaitUntil(func() bool {
		n, ok := l.FindRole(semantics.RoleButton, noteslua.Name)
		return ok && n.Value == "2"
	}, hung)
}

// followLinks follows the note that Work and Home both have, and expects Home's own note
// also after the links were unloaded and loaded again.
func followLinks(t *testing.T, tt opened, script string) {
	l := links{tt}
	l.Tap(noteslua.Name)
	wait(l.Tester, "links.lua: no such file", true)
	if err := os.WriteFile(script, []byte(noteslua.Script), 0o600); err != nil {
		t.Fatal(err)
	}
	l.command("Load links to notes")
	l.read()
	l.Tap(noteslua.Name)
	l.tap("NOTE-1")
	l.WaitUntil(func() bool { _, ok := l.FindRole(semantics.RoleLink, home); return ok }, hung)
	l.tap(work)
	wait(l.Tester, "Text of NOTE-1", true)
	wait(l.Tester, "NOTE-1 first in Work", true)
	chooseHome := func() {
		l.tap("NOTE-1")
		l.tap(home)
		wait(l.Tester, "NOTE-1 first in Home", true)
		l.Tap("Close " + home)
	}
	chooseHome()
	l.command("Unload links to notes")
	wait(l.Tester, noteslua.Name, false)
	l.command("Load links to notes")
	l.read()
	l.Tap(noteslua.Name)
	chooseHome()
	l.command("Unload links to notes")
	wait(l.Tester, noteslua.Name, false)
}

const (
	pictureEnv   = "DEMO_PICTURE"
	pictureFile  = "demo.png"
	pictureScale = 2
	offlineURL   = "http://127.0.0.1:1"
)

func picturePath(t *testing.T) string {
	t.Helper()
	if path := os.Getenv(pictureEnv); path != "" {
		return path
	}
	return filepath.Join(t.TempDir(), pictureFile)
}

// Set DEMO_PICTURE to keep the picture after the test.
func TestPicture(t *testing.T) {
	options := gowakutest.Options{Scale: pictureScale}
	err := demo{args: onAServer(t, offlineURL), options: options}.run(t, func(tt opened) {
		for i, text := range []string{"Water the plants", "Send the report on Friday", "Call the bank, then go on with NOTE-2"} {
			write(t, tt.notes(t, work), notes.Request{Number: string(rune('1' + i)), Text: text})
		}
		for i, text := range []string{"Buy paint", "Paint the door, see NOTE-1"} {
			write(t, tt.notes(t, home), notes.Request{Number: string(rune('1' + i)), Text: text})
		}
		wait(tt.Tester, work, true)
		tt.Tap(work)
		wait(tt.Tester, "NOTE-3 Call the bank", true)
		tt.Tap("NOTE-3 Call the bank, then go on with NOTE-2")
		tt.Tap(noteslua.Name)
		wait(tt.Tester, "NOTE-2 in Home", true)
		n, _ := tt.FindRole(semantics.RoleLink, "NOTE-1") // the first is in the text of no instance
		tt.TapAt(n.Rect.Center())
		wait(tt.Tester, "NOTE-1 is in:", true)
		tt.Unhover()
		tt.SaveScreenshot(picturePath(t))
	})
	if err != nil {
		t.Fatal(err)
	}
}

// gate holds each write to the server until the test lets it through, or ends it.
type gate struct {
	next    http.Handler
	asked   chan string // the text of each write
	through chan bool
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		g.next.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	var request notes.Request
	if err != nil || json.Unmarshal(body, &request) != nil {
		panic(http.ErrAbortHandler)
	}
	g.asked <- request.Text
	if !<-g.through {
		panic(http.ErrAbortHandler)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	g.next.ServeHTTP(w, r)
}

// release answers each write with what through says until closed is closed, and returns
// what was asked.
func (g *gate) release(closed <-chan struct{}, through func(text string) bool) (asked []string) {
	for {
		select {
		case text := <-g.asked:
			asked = append(asked, text)
			g.through <- through(text)
		case <-closed:
			return asked
		}
	}
}

// close closes the window, and returns what the server was asked to write meanwhile.
func (g *gate) close(app gowaku.App, through func(text string) bool) (asked []string) {
	closed := make(chan struct{})
	var releasing sync.WaitGroup
	releasing.Go(func() { asked = g.release(closed, through) })
	app.OnClose()
	close(closed)
	releasing.Wait()
	return asked
}

// told is what was written to it, one write at a time.
type told chan string

func (w told) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

// edit changes a note of Work, and two of Shared while the first save of those is held.
func (g *gate) edit(t *testing.T, tt opened) {
	t.Helper()
	edit := func(row, id, text string) {
		wait(tt.Tester, row, true)
		tt.Tap(row)
		tt.Tap("Text of " + id)
		tt.Key(input.KeyEnd, input.ModControl)
		tt.Type(text)
	}
	tt.Tap(work)
	edit("NOTE-1 mine", "NOTE-1", "!")
	wait(tt.Tester, "NOTE-1 mine!", true)
	tt.Tap("Close Work")
	tt.Tap(shared)
	edit("NOTE-1 one", "NOTE-1", "A")
	g.asked <- <-g.asked // the first save of Shared is held by now, and still to be answered
	tt.Type("B")
	edit("NOTE-2 two", "NOTE-2", "X")
	tt.Tap("Close " + shared)
}

// The closing of the window does not return while a worker runs, so the suppliers outlive it.
func TestClosingTheWindowWaitsForWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release, closed := make(chan struct{}), make(chan struct{})
		w := workbench.New(t.Context(), welcome{})
		err := w.Load(workbench.Extension{Name: "Slow", Start: func(l *workbench.Load) error {
			l.Go(func(ctx context.Context) { <-ctx.Done(); <-release })
			return nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		c := &closer{w: w, after: func() <-chan time.Time { return make(chan time.Time) }, stderr: io.Discard}
		var closing sync.WaitGroup
		closing.Go(func() { c.app().OnClose(); close(closed) })
		synctest.Wait()
		select {
		case <-closed:
			t.Error("the window closed while a worker runs")
		default:
		}
		close(release)
		closing.Wait()
	})
}

// closing is one way to close the demo with unsaved texts.
type closing struct {
	lost, slow bool
	stored     []string // by the server
	reported   string
}

// Closing the window sends each waiting text once, before the suppliers stop.
func TestClosingTheWindowSavesWhatIsUnsaved(t *testing.T) {
	for name, c := range map[string]closing{
		"saved":             {lost: false, slow: false, stored: []string{"oneAB", "twoX"}, reported: ""},
		"the last one lost": {lost: true, slow: false, stored: []string{"oneAB", "two"}, reported: "release of \"Shared\": not known to be saved:\nNOTE-2: \"twoX\""},
		"past ten seconds":  {lost: false, slow: true, stored: []string{"oneAB", "twoX"}, reported: errOverrun.Error()},
	} {
		t.Run(name, func(t *testing.T) { closeWithUnsavedTexts(t, c) })
	}
}

func closeWithUnsavedTexts(t *testing.T, c closing) {
	server := serving(t)
	for i, text := range []string{"one", "two"} {
		write(t, server, notes.Request{Number: fmt.Sprint(i), Text: text})
	}
	g := &gate{next: supply.Handler(server), asked: make(chan string, 8), through: make(chan bool)}
	cut, said, path := make(chan time.Time, 1), make(told, 4), databaseFile(t)
	d := demo{
		args: []string{"--db", path, "--shared", served(t, g)}, stderr: said,
		after: func(time.Duration) <-chan time.Time { return cut },
	}
	var asked []string
	err := d.run(t, func(tt opened) {
		write(t, tt.notes(t, work), notes.Request{Number: "1", Text: "mine"})
		g.edit(t, tt)
		asked = g.close(tt.app, func(text string) bool {
			if c.slow && text == "oneA" {
				cut <- time.Now()
				if message := <-said; message != "shutdown incomplete\n" {
					t.Errorf("said %q", message)
				}
			}
			return !c.lost || text != "twoX"
		})
	})
	if want := []string{"oneA", "oneAB", "twoX"}; !slices.Equal(asked, want) {
		t.Fatalf("asked %q, want %q", asked, want)
	}
	if got := texts(t, server); !slices.Equal(got, c.stored) {
		t.Fatalf("Shared has %q, want %q", got, c.stored)
	}
	if got := texts(t, stored(t, path, "work")); !slices.Equal(got, []string{"mine!"}) {
		t.Fatalf("Work has %q", got)
	}
	if !reports(err, c.reported) || errors.Is(err, errOverrun) != c.slow || len(said) != 0 {
		t.Fatalf("closing returned %q, want %q, and said %d more", message(err), c.reported, len(said))
	}
}

// message is what main prints of err, before it exits with status 1. Without an err it prints
// nothing and exits with status 0.
func message(err error) string {
	var printed strings.Builder
	report(&printed, err)
	return strings.TrimSuffix(printed.String(), "\n")
}

// reports says whether what main prints of err ends with want, or is nothing if want is.
func reports(err error, want string) bool {
	if want == "" {
		return err == nil
	}
	return strings.HasSuffix(message(err), want)
}

// Closing the window says what a server that is down did not take, and nothing if all is saved.
func TestClosingTheWindowSaysWhatIsNotSaved(t *testing.T) {
	edit := func(tt opened) {
		tt.Tap("NOTE-1 one")
		tt.Tap("Text of NOTE-1")
		tt.Key(input.KeyEnd, input.ModControl)
		tt.Type(" more")
	}
	add := func(tt opened) {
		tt.Tap("New note")
		tt.Type("two")
		tt.Tap("Add note")
	}
	const header = "release of \"Shared\": not known to be saved:\n"
	for name, c := range map[string]struct {
		down     bool
		do       []func(opened)
		reported string
		stored   []string
	}{
		"an edit, the server down":       {down: true, do: []func(opened){edit}, reported: header + `NOTE-1: "one more"`, stored: []string{"one"}},
		"an added note, the server down": {down: true, do: []func(opened){add}, reported: header + `a new note: "two"`, stored: []string{"one"}},
		"nothing unsaved":                {down: false, do: []func(opened){edit, add}, reported: "", stored: []string{"one more", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			server := serving(t)
			write(t, server, notes.Request{Number: "0", Text: "one"})
			line := notestest.NewLine(t, served(t, supply.Handler(server)))
			said := make(told, 4)
			err := demo{args: onAServer(t, line.URL), stderr: said}.run(t, func(tt opened) {
				tt.Tap(shared)
				wait(tt.Tester, "NOTE-1 one", true)
				if c.down {
					line.Cut()
				}
				for _, do := range c.do {
					do(tt)
				}
			})
			if !reports(err, c.reported) || len(said) != 0 {
				t.Fatalf("closing returned %q, want %q, and said %d more", message(err), c.reported, len(said))
			}
			if got := texts(t, server); !slices.Equal(got, c.stored) {
				t.Fatalf("the server has %q, want %q", got, c.stored)
			}
		})
	}
}
