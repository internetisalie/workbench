package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/database"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notestest"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/config"
	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/input"
)

// inspected runs the demo's inspect with args, which is never to show a window.
func inspected(t *testing.T, args []string, stdout io.Writer) error {
	t.Helper()
	p := program{
		stdout: stdout, stderr: io.Discard, every: every, quit: func() {},
		after: func(time.Duration) <-chan time.Time { return nil },
		window: func(view, gowaku.App) error {
			t.Error("a window was shown")
			return nil
		},
	}
	return p.run(t.Context(), append([]string{"inspect"}, args...))
}

// emptyDir makes a new directory the working one, without settings in the environment.
func emptyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	return dir
}

func files(t *testing.T, dir string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// Inspect shows the components of the command that launch runs, and makes nothing.
func TestInspectThenLaunch(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		inspectThenLaunch(t, "local", func(plan string) bool { return !strings.Contains(plan, "demo/shared") },
			func(tt opened) {
				write(t, tt.notes(t, shared), notes.Request{Number: "1", Text: "kept here"})
			})
		if got := texts(t, stored(t, "notes.db", "shared")); !slices.Equal(got, []string{"kept here"}) {
			t.Fatalf("the database has %q of Shared", got)
		}
	})
	t.Run("a server", func(t *testing.T) {
		inspectThenLaunch(t, offlineURL, func(plan string) bool { return strings.Contains(plan, "demo/shared") },
			func(tt opened) {
				if _, err := tt.notes(t, shared).List(t.Context()); !errors.Is(err, notes.ErrUnreachable) {
					t.Fatalf("Shared is not on the server: %v", err)
				}
			})
	})
}

func inspectThenLaunch(t *testing.T, server string, planned func(string) bool, drive func(opened)) {
	dir := emptyDir(t)
	args := []string{"--shared", server}
	var plan bytes.Buffer
	if err := inspected(t, args, &plan); err != nil {
		t.Fatal(err)
	}
	t.Log(plan.String())
	for _, part := range []string{"demo/database.Owner", "demo/notes/notebooks.API", "demo/notes"} {
		if !strings.Contains(plan.String(), part) {
			t.Fatalf("the plan does not name %s:\n%s", part, plan.String())
		}
	}
	if !planned(plan.String()) {
		t.Fatalf("the plan has the wrong children:\n%s", plan.String())
	}
	if made := files(t, dir); made != nil {
		t.Fatalf("inspect made %q", made)
	}
	if err := (demo{args: args}).run(t, drive); err != nil {
		t.Fatal(err)
	}
}

// settingCase is where a run is told to keep its database, and the file it then opens.
type settingCase struct {
	properties  string // of application.properties
	environment string // STORAGE_PATH
	args        []string
	opens       string
}

// The database is the one of the strongest setting of storage.path.
func TestStoragePath(t *testing.T) {
	for name, c := range map[string]settingCase{
		"default":            {opens: "notes.db"},
		"a file":             {properties: "storage.path=local.db\n", opens: "local.db"},
		"the environment":    {properties: "storage.path=local.db\n", environment: "env.db", opens: "env.db"},
		"the command line":   {properties: "storage.path=local.db\n", environment: "env.db", args: []string{"--db", "flag.db"}, opens: "flag.db"},
		"a profile":          {properties: "storage.path=local.db\n", args: []string{"--profile", "spare"}, opens: "spare.db"},
	} {
		t.Run(name, func(t *testing.T) { opensDatabase(t, c) })
	}
}

func configure(t *testing.T, c settingCase) string {
	t.Helper()
	dir := emptyDir(t)
	settings := map[string]string{"application.properties": c.properties}
	if c.properties != "" {
		settings["application-spare.properties"] = "storage.path=spare.db\n"
	}
	for name, content := range settings {
		if content == "" {
			continue
		}
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if c.environment != "" {
		t.Setenv("STORAGE_PATH", c.environment)
	}
	return dir
}

func opensDatabase(t *testing.T, c settingCase) {
	dir := configure(t, c)
	before := files(t, dir)
	d := demo{args: append([]string{"--shared", "local"}, c.args...)}
	if err := d.run(t, func(opened) {}); err != nil {
		t.Fatal(err)
	}
	made := slices.DeleteFunc(files(t, dir), func(name string) bool { return slices.Contains(before, name) })
	if !slices.Equal(made, []string{c.opens}) {
		t.Fatalf("the demo made %q, want %s", made, c.opens)
	}
}

// An empty path is an error that names the setting, and no window opens.
func TestEmptyStoragePath(t *testing.T) {
	dir := emptyDir(t)
	p := demo{}.program(t, func(opened) { t.Error("a window was shown") })
	err := p.run(t.Context(), []string{"--shared", "local", "--db", ""})
	if err == nil || !strings.Contains(err.Error(), "storage.path") {
		t.Fatalf("got %v", err)
	}
	if made := files(t, dir); made != nil {
		t.Fatalf("the demo made %q", made)
	}
}

// What the command line cannot mean is refused, by name, before anything is made.
func TestRefusedCommandLine(t *testing.T) {
	for named, args := range map[string][]string{
		`"extra"`:                    {"extra"},
		"--bad":                      {"--bad"},
		`--shared "ftp://h"`:         {"--shared", "ftp://h"},
		`--shared "notes.db"`:        {"--shared", "notes.db"},
		`--shared ""`:                {"--shared", ""},
		`--shared "http:///nowhere"`: {"--shared", "http:///nowhere"},
	} {
		t.Run(named, func(t *testing.T) {
			dir := emptyDir(t)
			p := demo{}.program(t, func(opened) { t.Error("a window was shown") })
			for how, err := range map[string]error{
				"launch": p.run(t.Context(), args), "inspect": inspected(t, args, io.Discard),
			} {
				if err == nil || !strings.Contains(err.Error(), named) {
					t.Errorf("%s: got %v, want an error that names %s", how, err, named)
				}
			}
			if made := files(t, dir); made != nil {
				t.Fatalf("the demo made %q", made)
			}
		})
	}
}

var errFull = errors.New("the output is full")

type full struct{}

func (full) Write([]byte) (int, error) { return 0, errFull }

func TestInspectWithoutOutput(t *testing.T) {
	emptyDir(t)
	if err := inspected(t, nil, full{}); !errors.Is(err, errFull) {
		t.Fatalf("got %v", err)
	}
}

type probe struct{}

// The notebooks' child is given access to the database, and cannot reach its owner.
func TestChildCannotReachTheOwner(t *testing.T) {
	needsOwner := inject.NewModule("probe",
		inject.Provide[*probe](func(*database.Owner) *probe { return &probe{} }),
		inject.Offers[*probe](),
	)
	type children struct {
		Probe *inject.Handle[*probe] `inject:"notes"`
	}
	observer := observe.New(nil)
	defer func() {
		if err := observer.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	app, err := config.NewApplication("demo", nil, graph{observer: observer}.placements(needsOwner)...)
	if err != nil {
		t.Fatal(err)
	}
	plan := app.Container().Plan(inject.Command{Name: "probe", Run: func(context.Context, children) error { return nil }})
	if !errors.Is(plan.Err(), inject.ErrPrivate) {
		t.Fatalf("a need for the owner in the child is met: %v\n%s", plan.Err(), plan)
	}
}

// locked holds the writer's lock of the database at path until release is closed.
func locked(t *testing.T, path string, release <-chan struct{}) (released func()) {
	t.Helper()
	owner, err := database.New(database.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	access, err := database.Borrow(owner)
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan struct{})
	var holding sync.WaitGroup
	holding.Go(func() {
		err := access.Transact(context.Background(), func(*sql.Tx) error {
			close(held)
			<-release
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	})
	<-held
	return func() {
		holding.Wait()
		if err := owner.Shutdown(); err != nil {
			t.Error(err)
		}
	}
}

// way is how the window of a demo is made to close.
type way struct {
	signal syscall.Signal // or none: the user closes it
}

// A text that still waits to be saved when the window closes is saved before the components
// stop, whether the user closes it or a signal does.
func TestClosingSavesBeforeTheComponentsStop(t *testing.T) {
	for name, w := range map[string]way{
		"the window": {},
		"interrupt":  {signal: syscall.SIGINT},
		"SIGTERM":    {signal: syscall.SIGTERM},
	} {
		t.Run(name, func(t *testing.T) { closeWhileSaving(t, w) })
	}
}

func closeWhileSaving(t *testing.T, w way) {
	path := databaseFile(t)
	closingBegun, release := make(chan struct{}), make(chan struct{})
	d := demo{args: []string{"--db", path, "--shared", "local"}, after: func(time.Duration) <-chan time.Time {
		close(closingBegun)
		return nil
	}}
	var releasing sync.WaitGroup
	defer releasing.Wait()
	var released func()
	err := d.run(t, func(tt opened) {
		write(t, tt.notes(t, work), notes.Request{Number: "1", Text: "mine"})
		tt.Tap(work)
		wait(tt.Tester, "NOTE-1 mine", true)
		tt.Tap("NOTE-1 mine")
		tt.Tap("Text of NOTE-1")
		tt.Key(input.KeyEnd, input.ModControl)
		released = locked(t, path, release)
		tt.Type("!")
		wait(tt.Tester, "Saving…", true)
		releasing.Go(func() { <-closingBegun; close(release) })
		if w.signal != 0 {
			signalled(t, tt, w.signal)
		}
	})
	released()
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(t, stored(t, path, "work")); !slices.Equal(got, []string{"mine!"}) {
		t.Fatalf("Work has %q", got)
	}
}

// signalled sends the signal to the demo and waits until it asks for the window to close.
func signalled(t *testing.T, tt opened, signal syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(syscall.Getpid(), signal); err != nil {
		t.Fatal(err)
	}
	tt.WaitUntil(func() bool {
		select {
		case <-tt.quit:
			return true
		default:
			return false
		}
	}, hung)
}

// Work in the database and Shared over HTTP keep the same contract.
func TestBothSuppliersBehaveAlike(t *testing.T) {
	address := served(t, supply.Handler(serving(t)))
	err := demo{args: onAServer(t, address)}.run(t, func(tt opened) {
		for _, instance := range []string{work, shared} {
			t.Run(instance, func(t *testing.T) { notestest.Behavior(t, tt.notes(t, instance)) })
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
