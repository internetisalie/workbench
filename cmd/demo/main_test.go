package main

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/component"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"golang.org/x/image/font/gofont/goregular"
)

const every = 20 * time.Millisecond

func start(t *testing.T, rows ...component.Row) *component.Host {
	t.Helper()
	host, err := component.Start(t.Context(), component.NewPlan(rows...), component.Options{Name: "demo"})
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

func window(t *testing.T, s settings, options gowakutest.Options) (*component.Host, *gowakutest.Tester) {
	t.Helper()
	host := start(t, s.table()...)
	w := workbench.New(t.Context(), welcome{})
	t.Cleanup(w.Close)
	for _, ext := range extensions(w, host, s) {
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

func list(t *testing.T, host *component.Host, instance string) notes.List {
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

	wait(tt, "It is not known whether the change was saved.", true)
	line.Restore()
	wait(tt, "NOTE-2 second", true)
	wait(tt, "Shared is ", false)
	wait(tt, "This list may be old.", false)
	wait(tt, "It is not known whether", true) // nobody asked again
	tt.Tap("Ask again")
	wait(tt, "waiting for an answer", false)
	wait(tt, "Dismiss", false)
	if n := notestest.Count(list(t, server, "Server"), "second"); n != 1 {
		t.Fatalf("stored %d times", n)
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
	wait(tt, "Work/store: failed", true)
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
		supply.Of(host, instance).Write(t.Context(), notes.Request{Number: "1", Text: "first in " + instance})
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
	tt.Tap(noteslua.Name)
	tap("NOTE-1")
	link(home, true)
	tap(work)
	wait(tt, "Text of NOTE-1", true)
	wait(tt, "first in Work", true)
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

// Proof 9, the half about the component host.
func TestComponentHostImportsNoWindow(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "code.internetisalie.net/glimmer/component").Output()
	if err != nil {
		t.Fatal(err)
	}
	for path := range strings.FieldsSeq(string(out)) {
		for _, part := range []string{"gowaku", "golua", "workbench"} {
			if strings.Contains(path, part) {
				t.Errorf("the component host imports %s", path)
			}
		}
	}
}

// TestPicture writes a picture of the window to the file DEMO_PICTURE names.
func TestPicture(t *testing.T) {
	path := os.Getenv("DEMO_PICTURE")
	if path == "" {
		t.Skip("DEMO_PICTURE is not set")
	}
	s := files(t)
	s.shared = "http://127.0.0.1:1" // nobody is there
	host, tt := window(t, s, gowakutest.Options{Scale: 2})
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
	tt.SaveScreenshot(path)
}
