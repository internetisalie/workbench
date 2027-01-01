package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/inject/v2"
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
	wait(tt, "Dismiss", false)
	if n := notestest.Count(list(t, server, "Server"), "second"); n != 1 {
		t.Fatalf("stored %d times", n)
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

type failingWriter struct {
	err   error
	limit int
}

func (w failingWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.limit >= 0 && len(p) > w.limit {
		return w.limit, nil
	}
	return len(p), nil
}

// loom:tc LDT-065-REQ#TC-28
func TestPrintPlanPlacementsAndWriteErrors(t *testing.T) {
	t.Run("shared URL", func(t *testing.T) {
		dir := t.TempDir()
		s := settings{work: filepath.Join(dir, "work.notes"), home: filepath.Join(dir, "home.notes"), shared: offlineURL, every: every}
		out := runValidPlan(t, s)
		assertPlanContains(t, out, []string{`module "notes-timing" in "demo"`, `module "notes-file" in "demo/Work"`, `module "notes-file" in "demo/Home"`, `module "notes-server" in "demo/Shared"`})
		assertNoFilesCreated(t, []string{s.work, s.home})
	})
	t.Run("shared file", func(t *testing.T) {
		dir := t.TempDir()
		s := settings{work: filepath.Join(dir, "work.notes"), home: filepath.Join(dir, "home.notes"), shared: filepath.Join(dir, "shared.notes"), every: every}
		out := runValidPlan(t, s)
		assertPlanContains(t, out, []string{`module "notes-timing" in "demo"`, `module "notes-file" in "demo/Work"`, `module "notes-file" in "demo/Home"`, `module "notes-file" in "demo/Shared"`})
		assertNoFilesCreated(t, []string{s.work, s.home, s.shared})
	})
	t.Run("failing and short writers", testPrintPlanWriteFailures)
}

func runValidPlan(t *testing.T, s settings) string {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := runPlan(&out, &errOut, s.table()); code != 0 {
		t.Fatalf("runPlan exit = %d, stderr = %q", code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", errOut.String())
	}
	return out.String()
}

func assertPlanContains(t *testing.T, text string, wants []string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("plan missing %q:\n%s", want, text)
		}
	}
}

func assertNoFilesCreated(t *testing.T, paths []string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("plan created or found %s: %v", path, err)
		}
	}
}

const shortWriteBytes = 4

func testPrintPlanWriteFailures(t *testing.T) {
	s := files(t)
	s.shared = offlineURL
	writeErr := errors.New("broken pipe")
	var errOut bytes.Buffer
	if code := runPlan(failingWriter{err: writeErr}, &errOut, s.table()); code == 0 {
		t.Fatal("runPlan with failing writer exited 0, want nonzero")
	}
	if !strings.Contains(errOut.String(), writeErr.Error()) {
		t.Fatalf("stderr %q missing write cause %q", errOut.String(), writeErr.Error())
	}
	if err := printPlan(failingWriter{limit: shortWriteBytes}, s.table()); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("printPlan(short writer) = %v, want %v", err, io.ErrShortWrite)
	}
	if err := printPlan(nil, s.table()); !errors.Is(err, errNilPlanOutput) {
		t.Fatalf("printPlan(nil) = %v, want %v", err, errNilPlanOutput)
	}
	assertPlanAndWriteErrorsJoined(t, writeErr)
}

func assertPlanAndWriteErrorsJoined(t *testing.T, writeErr error) {
	t.Helper()
	badRows := []supply.Row{
		{Instance: work, Module: inject.NewModule("empty-work")},
		{Instance: home, Module: inject.NewModule("empty-home")},
		{Instance: shared, Module: inject.NewModule("empty-shared")},
	}
	err := printPlan(failingWriter{err: writeErr}, badRows)
	if !errors.Is(err, inject.ErrMissing) || !errors.Is(err, writeErr) {
		t.Fatalf("printPlan(bad plan + failing writer) = %v, want both %v and %v", err, inject.ErrMissing, writeErr)
	}
}
