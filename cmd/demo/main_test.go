package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/component"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/input"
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
	for _, ext := range extensions(host, s.every) {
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

// TestPicture writes a picture of the window to the file DEMO_PICTURE names.
func TestPicture(t *testing.T) {
	path := os.Getenv("DEMO_PICTURE")
	if path == "" {
		t.Skip("DEMO_PICTURE is not set")
	}
	s := files(t)
	s.shared = "http://127.0.0.1:1" // nobody is there
	host, tt := window(t, s, gowakutest.Options{Scale: 2})
	for i, text := range []string{"Water the plants", "Send the report on Friday", "Call the bank"} {
		supply.Of(host, work).Write(t.Context(), notes.Request{Number: string(rune('1' + i)), Text: text})
	}
	wait(tt, "Work", true)
	tt.Tap("Work")
	tt.Tap("Shared")
	wait(tt, "NOTE-3 Call the bank", true)
	wait(tt, "Shared is unreachable", true)
	tt.Tap("NOTE-2 Send the report on Friday")
	tt.Tap("Save")
	wait(tt, "waiting for an answer", false)
	wait(tt, "Dismiss", false)
	tt.SaveScreenshot(path)
}
