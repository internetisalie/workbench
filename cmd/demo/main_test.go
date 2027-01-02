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
	"testing"
	"testing/synctest"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"golang.org/x/image/font/gofont/goregular"
)

const every = 20 * time.Millisecond

func start(t *testing.T, rows ...supply.Row) *supply.Host {
	t.Helper()
	host, err := supply.Start(t.Context(), "demo", nil, rows...)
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

func window(t *testing.T, s settings, options gowakutest.Options) (*supply.Host, *gowakutest.Tester) {
	t.Helper()
	host := start(t, s.table()...)
	w := workbench.New(t.Context(), welcome{})
	t.Cleanup(w.Close)
	for _, ext := range extensions(context.Background(), w, host, s) {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	options.Width, options.Height, options.Fonts = 1200, 760, [][]byte{goregular.TTF}
	return host, gowakutest.New(t, w.Window(), options)
}

func files(t *testing.T) settings {
	dir := t.TempDir()
	return settings{work: filepath.Join(dir, "work"), home: filepath.Join(dir, "home"), shared: filepath.Join(dir, "shared"), every: every}
}

func wait(tt *gowakutest.Tester, part string, want bool) {
	tt.WaitUntil(func() bool {
		_, ok := tt.FindFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, part) })
		return ok == want
	}, 20*time.Second)
}

func list(t *testing.T, host *supply.Host, instance string) notes.List {
	t.Helper()
	l, err := supply.Of(host, instance).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// Proof 8 with the panel.
func TestLostAnswerInTheWindow(t *testing.T) {
	server := start(t, supply.InFile("Server", filepath.Join(t.TempDir(), "notes"), ""))
	served := httptest.NewServer(supply.Handler(supply.Of(server, "Server")))
	line := notestest.NewLine(t, served.URL)
	t.Cleanup(func() { line.Cut(); served.CloseClientConnections(); served.Close() })
	s := files(t)
	s.shared = line.URL
	host, tt := window(t, s, gowakutest.Options{})
	add := func(text string) {
		tt.Tap("New note")
		tt.Type(text)
		tt.Tap("Add note")
	}

	tt.Tap("Shared")
	wait(tt, "There are no notes.", true)
	add("first")
	wait(tt, "NOTE-1 first", true)
	wait(tt, "waiting for an answer", false)
	wait(tt, "Dismiss", false)

	line.LoseNextAnswer()
	add("second")
	wait(tt, "It is not known whether", true)
	wait(tt, "Shared is unreachable", true)
	wait(tt, "Shared/connection", false)
	tt.Tap("Details")
	wait(tt, "Shared/connection", true)
	tt.Tap("Hide details")
	wait(tt, "Shared/connection", false)
	wait(tt, "This list may be old.", true)
	wait(tt, "NOTE-1 first", true)
	if n := notestest.Count(list(t, server, "Server"), "second"); n != 1 {
		t.Fatalf("the server has it %d times", n)
	}
	if n := len(list(t, host, work).Notes) + len(list(t, host, home).Notes); n != 0 {
		t.Fatalf("%d notes elsewhere", n)
	}
	tt.Tap("Close Shared")
	tt.Tap("Work")
	wait(tt, "Work is ", false)
	add("elsewhere")
	wait(tt, "NOTE-1 elsewhere", true)
	tt.Tap("Close Work")

	tt.Tap("Shared")
	tt.Tap("Ask again")
	wait(tt, "waiting for an answer", false)
	wait(tt, "It is not known whether", true)

	wait(tt, "It is not known whether this was done.", true)
	line.Restore()
	wait(tt, "NOTE-2 second", true)
	wait(tt, "Shared is ", false)
	wait(tt, "This list may be old.", false)
	wait(tt, "It is not known whether", true) // nobody asked again
	tt.Tap("Ask again")
	wait(tt, "waiting for an answer", false)
	tt.Tap("Dismiss") // of the accepted row, which the opening that asked did not show
	wait(tt, "Dismiss", false)
	if n := notestest.Count(list(t, server, "Server"), "second"); n != 1 {
		t.Fatalf("stored %d times", n)
	}
}

// Saved stays below the field until the text changes, here or by another writer.
func TestSavedStaysInTheWindow(t *testing.T) {
	server := start(t, supply.InFile("Server", filepath.Join(t.TempDir(), "notes"), ""))
	served := httptest.NewServer(supply.Handler(supply.Of(server, "Server")))
	t.Cleanup(func() { served.CloseClientConnections(); served.Close() })
	s := files(t)
	s.shared = served.URL
	host, tt := window(t, s, gowakutest.Options{})
	for instance, store := range map[string]notes.Notes{work: supply.Of(host, work), shared: supply.Of(server, "Server")} {
		t.Run(instance, func(t *testing.T) {
			write := func(number, id, text string) {
				t.Helper()
				if r := store.Write(t.Context(), notes.Request{Number: number, ID: id, Text: text}); r.Outcome != notes.Accepted {
					t.Fatalf("%+v", r)
				}
			}
			write("1", "", "one")
			tt.Tap(instance)
			wait(tt, "NOTE-1 one", true)
			tt.Tap("NOTE-1 one")
			tt.Tap("Text of NOTE-1")
			tt.Key(input.KeyEnd, input.ModControl)
			tt.Type("!")
			wait(tt, "NOTE-1 one!", true)
			write("2", "", "two")
			wait(tt, "NOTE-2 two", true)
			wait(tt, "Saving…", false)
			if _, ok := tt.Find("Saved"); !ok {
				t.Fatalf("the saved note does not say so after a later list\n%s", tt.Dump())
			}
			write("3", "NOTE-1", "theirs")
			wait(tt, "NOTE-1 theirs", true)
			if _, ok := tt.Find("Saved"); ok {
				t.Fatal("the text of another writer is called saved")
			}
			tt.Tap("Close " + instance)
		})
	}
}

// Nine unknown outcomes leave the list and the form their room. With DEMO_MANY_PICTURE set,
// it writes a picture to that file.
func TestManyUnknownOutcomes(t *testing.T) {
	server := start(t, supply.InFile("Server", filepath.Join(t.TempDir(), "notes"), ""))
	served := httptest.NewServer(supply.Handler(supply.Of(server, "Server")))
	line := notestest.NewLine(t, served.URL)
	t.Cleanup(func() { line.Cut(); served.CloseClientConnections(); served.Close() })
	s := files(t)
	s.shared = line.URL
	options := gowakutest.Options{}
	picture := os.Getenv("DEMO_MANY_PICTURE")
	if picture != "" {
		options.Scale = 2
	}
	_, tt := window(t, s, options)
	outcomes := func() int { return len(tt.FindAll("Dismiss")) }
	add := func(text string) {
		tt.Tap("New note")
		tt.Type(text)
		tt.Tap("Add note")
		wait(tt, "waiting for an answer", false)
	}
	tt.Tap("Shared")
	wait(tt, "There are no notes.", true)
	add("first")
	wait(tt, "NOTE-1 first", true)
	line.LoseNextAnswer()
	const many = 9
	for i := range many {
		add(fmt.Sprintf("lost %d", i+1))
	}
	wait(tt, "Shared is unreachable", true)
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
	wait(tt, "Add “lost 1”", false)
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
}

// A store that does not open is shown in its panel, and the others work.
func TestFailedStoreInTheWindow(t *testing.T) {
	s := files(t)
	s.work = filepath.Join(s.work, "missing", "work")
	_, tt := window(t, s, gowakutest.Options{})
	tt.Key(input.Key1, input.ModControl)
	wait(tt, "Work is failed", true)
	tt.Tap("Details")
	wait(tt, "supply.journal (module", true)
	tt.Tap("New note")
	tt.Type("lost")
	tt.Tap("Add note")
	wait(tt, "refused: the notes service is not running", true)
	tt.Key(input.Key2, input.ModControl)
	wait(tt, "There are no notes.", true)
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
}

// The links with the real components, and the script from a file.
func TestLinksInTheWindow(t *testing.T) {
	s := files(t)
	s.script = filepath.Join(t.TempDir(), "links.lua")
	host, tt := window(t, s, gowakutest.Options{})
	for _, instance := range []string{work, home} {
		supply.Of(host, instance).Write(t.Context(), notes.Request{Number: "1", Text: "first in " + instance + ", not NOTE-2"})
	}
	command := func(name string) {
		tt.Key(input.KeyP, input.ModControl|input.ModShift)
		tt.Type(name)
		tt.Key(input.KeyEnter, 0)
	}
	link := func(label string, want bool) {
		tt.WaitUntil(func() bool { _, ok := tt.FindRole(semantics.RoleLink, label); return ok == want }, 20*time.Second)
	}
	tap := func(label string) {
		link(label, true)
		n, _ := tt.FindRole(semantics.RoleLink, label)
		tt.TapAt(n.Rect.Center())
	}
	tt.Tap(noteslua.Name)
	wait(tt, "links.lua: no such file", true)

	if err := os.WriteFile(s.script, []byte(noteslua.Script), 0o600); err != nil {
		t.Fatal(err)
	}
	command("Load links to notes")
	tt.WaitUntil(func() bool { // it has read both
		n, ok := tt.FindRole(semantics.RoleButton, noteslua.Name)
		return ok && n.Value == "2"
	}, 20*time.Second)
	tt.Tap(noteslua.Name)
	tap("NOTE-1")
	link(home, true)
	tap(work)
	wait(tt, "Text of NOTE-1", true)
	wait(tt, "NOTE-1 first in Work", true)
	// Home's own note, also after the links were unloaded and loaded again.
	chooseHome := func() {
		tap("NOTE-1")
		tap(home)
		wait(tt, "NOTE-1 first in Home", true)
		tt.Tap("Close " + home)
	}
	chooseHome()
	command("Unload links to notes")
	wait(tt, noteslua.Name, false)
	command("Load links to notes")
	tt.WaitUntil(func() bool {
		n, ok := tt.FindRole(semantics.RoleButton, noteslua.Name)
		return ok && n.Value == "2"
	}, 20*time.Second)
	tt.Tap(noteslua.Name)
	chooseHome()
	tap("NOTE-1")
	tap(work)
	tt.Tap("Close Work")
	if err := host.Stop(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	link(work, false)          // of the choices
	tt.WaitUntil(func() bool { // only Home has the note now
		if _, ok := tt.Find("Close " + home); !ok {
			tap("NOTE-1")
		}
		_, ok := tt.Find("Close " + home)
		return ok
	}, 20*time.Second)
	command("Unload links to notes")
	wait(tt, noteslua.Name, false)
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
	s := files(t)
	s.shared = offlineURL
	host, tt := window(t, s, gowakutest.Options{Scale: pictureScale})
	for i, text := range []string{"Water the plants", "Send the report on Friday", "Call the bank, then go on with NOTE-2"} {
		supply.Of(host, work).Write(t.Context(), notes.Request{Number: string(rune('1' + i)), Text: text})
	}
	for i, text := range []string{"Buy paint", "Paint the door, see NOTE-1"} {
		supply.Of(host, home).Write(t.Context(), notes.Request{Number: string(rune('1' + i)), Text: text})
	}
	wait(tt, work, true)
	tt.Tap(work)
	wait(tt, "NOTE-3 Call the bank", true)
	tt.Tap("NOTE-3 Call the bank, then go on with NOTE-2")
	tt.Tap(noteslua.Name)
	wait(tt, "NOTE-2 in Home", true)
	n, _ := tt.FindRole(semantics.RoleLink, "NOTE-1") // the first is in the text of no instance
	tt.TapAt(n.Rect.Center())
	wait(tt, "NOTE-1 is in:", true)
	tt.Unhover()
	tt.SaveScreenshot(picturePath(t))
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

// told is what was written to it, one write at a time.
type told chan string

func (w told) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

// closing is the demo with unsaved texts: the save of oneA is held, oneAB and twoX wait.
type closing struct {
	server, host *supply.Host
	gate         *gate
	c            *closer
	cut          chan time.Time
	said         told
}

func unsaved(t *testing.T) *closing {
	t.Helper()
	d := &closing{cut: make(chan time.Time, 1), said: make(told, 4)}
	d.server = start(t, supply.InFile("Server", filepath.Join(t.TempDir(), "notes"), ""))
	for i, text := range []string{"one", "two"} {
		supply.Of(d.server, "Server").Write(t.Context(), notes.Request{Number: fmt.Sprint(i), Text: text})
	}
	d.gate = &gate{next: supply.Handler(supply.Of(d.server, "Server")), asked: make(chan string, 8), through: make(chan bool)}
	served := httptest.NewServer(d.gate)
	t.Cleanup(served.Close)
	s := files(t)
	s.shared = served.URL
	d.host = start(t, s.table()...)
	supply.Of(d.host, work).Write(t.Context(), notes.Request{Number: "1", Text: "mine"})
	d.c = &closer{w: loaded(t, d.host, s), after: func() <-chan time.Time { return d.cut }, stderr: d.said}
	d.edit(t)
	return d
}

// loaded is a workbench with the extensions of the demo.
func loaded(t *testing.T, host *supply.Host, s settings) *workbench.Workbench {
	t.Helper()
	w := workbench.New(t.Context(), welcome{})
	t.Cleanup(w.Close)
	for _, ext := range extensions(context.Background(), w, host, s) {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// edit changes a note of Work, and two of Shared while the first save of those is held.
func (d *closing) edit(t *testing.T) {
	t.Helper()
	tt := gowakutest.New(t, d.c.app().Home, gowakutest.Options{Width: 1200, Height: 760, Fonts: [][]byte{goregular.TTF}})
	edit := func(row, id, text string) {
		wait(tt, row, true)
		tt.Tap(row)
		tt.Tap("Text of " + id)
		tt.Key(input.KeyEnd, input.ModControl)
		tt.Type(text)
	}
	tt.Tap(work)
	edit("NOTE-1 mine", "NOTE-1", "!")
	wait(tt, "NOTE-1 mine!", true)
	tt.Tap("Close Work")
	tt.Tap(shared)
	edit("NOTE-1 one", "NOTE-1", "A")
	d.gate.asked <- <-d.gate.asked // the first save of Shared is held by now, and still to be answered
	tt.Type("B")
	edit("NOTE-2 two", "NOTE-2", "X")
	tt.Tap("Close " + shared)
}

// close closes the window, and returns what Shared was asked to write meanwhile.
func (d *closing) close(through func(text string) bool) (asked []string) {
	closed := make(chan struct{})
	var releasing sync.WaitGroup
	releasing.Go(func() { asked = d.gate.release(closed, through) })
	d.c.app().OnClose()
	close(closed)
	releasing.Wait()
	return asked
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

// texts are those of the notes of instance.
func texts(t *testing.T, host *supply.Host, instance string) (all []string) {
	t.Helper()
	for _, note := range list(t, host, instance).Notes {
		all = append(all, note.Text)
	}
	return all
}

// Closing the window sends each waiting text once, before the suppliers stop.
func TestClosingTheWindowSavesWhatIsUnsaved(t *testing.T) {
	for name, c := range map[string]struct {
		lost, slow bool
		stored     []string
		reported   string
	}{
		"saved":             {lost: false, slow: false, stored: []string{"oneAB", "twoX"}, reported: ""},
		"the last one lost": {lost: true, slow: false, stored: []string{"oneAB", "two"}, reported: "release of \"Shared\": not known to be saved:\nNOTE-2: \"twoX\""},
		"past ten seconds":  {lost: false, slow: true, stored: []string{"oneAB", "twoX"}, reported: errOverrun.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			d := unsaved(t)
			asked := d.close(func(text string) bool {
				if c.slow && text == "oneA" {
					d.cut <- time.Now()
					if said := <-d.said; said != "shutdown incomplete\n" {
						t.Errorf("said %q", said)
					}
				}
				return !c.lost || text != "twoX"
			})
			if want := []string{"oneA", "oneAB", "twoX"}; !slices.Equal(asked, want) {
				t.Fatalf("asked %q, want %q", asked, want)
			}
			if got := texts(t, d.server, "Server"); !slices.Equal(got, c.stored) {
				t.Fatalf("Shared has %q, want %q", got, c.stored)
			}
			if got := texts(t, d.host, work); !slices.Equal(got, []string{"mine!"}) {
				t.Fatalf("Work has %q", got)
			}
			if got := message(d.c.err); got != c.reported || errors.Is(d.c.err, errOverrun) != c.slow || len(d.said) != 0 {
				t.Fatalf("closing returned %q, want %q, and said %d more", got, c.reported, len(d.said))
			}
		})
	}
}

// message is what main prints of err, before it exits with status 1. Without an err it prints
// nothing and exits with status 0.
func message(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// onALine is Shared with one note on a server, and the demo's settings to reach it over a
// line that can be cut.
func onALine(t *testing.T) (*supply.Host, *notestest.Line, settings) {
	t.Helper()
	server := start(t, supply.InFile("Server", filepath.Join(t.TempDir(), "notes"), ""))
	supply.Of(server, "Server").Write(t.Context(), notes.Request{Number: "0", Text: "one"})
	served := httptest.NewServer(supply.Handler(supply.Of(server, "Server")))
	line := notestest.NewLine(t, served.URL)
	t.Cleanup(func() { line.Cut(); served.CloseClientConnections(); served.Close() })
	s := files(t)
	s.shared = line.URL
	return server, line, s
}

// Closing the window says what a server that is down did not take, and nothing if all is saved.
func TestClosingTheWindowSaysWhatIsNotSaved(t *testing.T) {
	edit := func(tt *gowakutest.Tester) {
		tt.Tap("NOTE-1 one")
		tt.Tap("Text of NOTE-1")
		tt.Key(input.KeyEnd, input.ModControl)
		tt.Type(" more")
	}
	add := func(tt *gowakutest.Tester) {
		tt.Tap("New note")
		tt.Type("two")
		tt.Tap("Add note")
	}
	const header = "release of \"Shared\": not known to be saved:\n"
	for name, c := range map[string]struct {
		down     bool
		do       []func(*gowakutest.Tester)
		reported string
		stored   []string
	}{
		"an edit, the server down":       {down: true, do: []func(*gowakutest.Tester){edit}, reported: header + `NOTE-1: "one more"`, stored: []string{"one"}},
		"an added note, the server down": {down: true, do: []func(*gowakutest.Tester){add}, reported: header + `a new note: "two"`, stored: []string{"one"}},
		"nothing unsaved":                {down: false, do: []func(*gowakutest.Tester){edit, add}, reported: "", stored: []string{"one more", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			server, line, s := onALine(t)
			said := make(told, 4)
			demo := &closer{w: loaded(t, start(t, s.table()...), s), after: func() <-chan time.Time { return nil }, stderr: said}
			tt := gowakutest.New(t, demo.app().Home, gowakutest.Options{Width: 1200, Height: 760, Fonts: [][]byte{goregular.TTF}})
			tt.Tap(shared)
			wait(tt, "NOTE-1 one", true)
			if c.down {
				line.Cut()
			}
			for _, do := range c.do {
				do(tt)
			}
			demo.app().OnClose()
			if got := message(demo.err); got != c.reported || len(said) != 0 {
				t.Fatalf("closing returned %q, want %q, and said %d more", got, c.reported, len(said))
			}
			if stored := texts(t, server, "Server"); !slices.Equal(stored, c.stored) {
				t.Fatalf("the server has %q, want %q", stored, c.stored)
			}
		})
	}
}
