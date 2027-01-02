package samplelog

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/logs"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

// hands is a clock that the test moves: its time stands, and it ticks when the test says.
type hands struct {
	seconds, fiveSeconds chan time.Time
	stopped              chan time.Duration // the tickers that were stopped
}

func newHands() hands {
	return hands{seconds: make(chan time.Time), fiveSeconds: make(chan time.Time), stopped: make(chan time.Duration, 8)}
}

func (h hands) clock() clock {
	return clock{
		now: func() time.Time { return time.Date(2027, 1, 2, 15, 4, 5, 0, time.UTC) },
		every: func(d time.Duration) (<-chan time.Time, func()) {
			ticks := map[time.Duration]chan time.Time{time.Second: h.seconds, 5 * time.Second: h.fiveSeconds}
			return ticks[d], func() { h.stopped <- d }
		},
	}
}

// loaded is a workbench with exts, and its window.
func loaded(t *testing.T, exts ...workbench.Extension) (*workbench.Workbench, *gowakutest.Tester) {
	t.Helper()
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	for _, ext := range exts {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	return w, gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Height: 600, Fonts: [][]byte{goregular.TTF, gomono.TTF}})
}

// closed closes w and fails unless its sources end.
func closed(t *testing.T, w *workbench.Workbench) {
	t.Helper()
	w.Close()
	if err := workbench.Drain(t.Context(), w); err != nil {
		t.Fatal(err)
	}
}

// shows waits for a row with text in it.
func shows(t *testing.T, tt *gowakutest.Tester, text string) {
	t.Helper()
	tt.WaitUntil(func() bool {
		_, ok := tt.FindFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, text) })
		return ok
	}, 0)
}

func TestTheSampleLogWritesOnBothStreams(t *testing.T) {
	h := newHands()
	w, tt := loaded(t, extension(sample(h.clock())))
	tt.Tap("Sample log")
	shows(t, tt, "15:04:05.000  stdout  Sample line 1")
	shows(t, tt, "15:04:05.000  stderr  Sample warning 1")
	h.seconds <- time.Time{}
	shows(t, tt, "stdout  Sample line 2")
	h.fiveSeconds <- time.Time{}
	shows(t, tt, "stderr  Sample warning 2")

	tt.Tap("Close Sample log")
	tt.Settle()
	for range 2 {
		<-h.stopped
	}
	tt.Tap("Sample log")
	shows(t, tt, "stdout  Sample line 1")
	w.Unload("Sample log")
	closed(t, w)
}

// The source says that it is open before its first line is there.
func TestTheSampleLogSaysThatItIsOpen(t *testing.T) {
	held, release := newHands().clock(), make(chan struct{})
	every := held.every
	held.every = func(d time.Duration) (<-chan time.Time, func()) {
		<-release
		return every(d)
	}
	w, tt := loaded(t, extension(sample(held)))
	tt.Tap("Sample log")
	if _, ok := tt.Find("No logs"); !ok {
		t.Fatal(tt.Dump())
	}
	close(release)
	closed(t, w)
}

// written keeps the lines that each source is handed, by the name of the source.
type written map[string]*logs.Lines

func (w written) source(name string) source {
	return func(_ *workbench.Load, lines *logs.Lines) func() {
		w[name] = lines
		return nil
	}
}

// beside is an extension of its own with the viewer in its panel.
func beside(name string, open source) workbench.Extension {
	return workbench.Extension{Name: name, Start: func(l *workbench.Load) error {
		log := logs.New(l, func(lines *logs.Lines) func() { return open(l, lines) })
		l.Panel(workbench.PanelOptions{ID: "log", Title: name, Icon: icons.File(),
			Build: func(string) gowaku.Widget { return workbench.Fill{Child: log.View()} }})
		return nil
	}}
}

// filtersItsOwn writes a line into the open viewer and fails unless it has the controls,
// shows and copies that line, and had no filter before.
func filtersItsOwn(t *testing.T, tt *gowakutest.Tester, lines *logs.Lines, name string) {
	t.Helper()
	lines.Write("stdout", []byte("line of "+name+"\n"))
	tt.Settle()
	if filter, _ := tt.Find("Filter logs"); filter.Value != "" {
		t.Fatalf("%s opens with the filter %q", name, filter.Value)
	}
	tt.Tap("Filter logs")
	tt.Type(name)
	for _, label := range []string{"Jump to latest", "Copy logs", "Clear logs", "stdout  line of " + name} {
		if _, ok := tt.Find(label); !ok {
			t.Fatalf("%s has no %q\n%s", name, label, tt.Dump())
		}
	}
	tt.Tap("Copy logs")
	if got := tt.Clipboard(); got != "line of "+name {
		t.Fatalf("%s copied %q", name, got)
	}
}

// Another extension in the same window has the same viewer, with its own lines and filter.
func TestAnotherExtensionHasTheSameViewer(t *testing.T) {
	lines := written{}
	_, tt := loaded(t, extension(lines.source("Sample log")), beside("Other", lines.source("Other")))
	for _, name := range []string{"Sample log", "Other"} {
		tt.Tap(name)
		filtersItsOwn(t, tt, lines[name], name)
		tt.Tap("Close " + name)
	}
}

// window keeps what it is handed until the test runs it.
type window chan func()

func (w window) Update(fn func()) { w <- fn }

// holds fails unless, once all is still, want lines wait for the window.
func (w window) holds(t *testing.T, want int) {
	t.Helper()
	synctest.Wait()
	if got := len(w); got != want {
		t.Fatalf("%d lines wait for the window, want %d", got, want)
	}
}

// ticking is a feed into w whose clock has ticked twice.
func ticking(w window) feed {
	ticks := make(chan time.Time, 2)
	ticks <- time.Time{}
	ticks <- time.Time{}
	return feed{window: w, lines: &logs.Lines{}, stopped: make(chan struct{}), clock: clock{
		now:   time.Now,
		every: func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} },
	}}
}

// A source writes its next line only once the window has taken the one before, and stops
// waiting when its opening or its loading ends.
func TestTheSourceWaitsForTheWindow(t *testing.T) {
	for _, end := range []string{"opening", "loading"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, unload := context.WithCancel(t.Context())
				defer unload()
				taking := make(window, 10)
				f := ticking(taking)
				var writing sync.WaitGroup
				writing.Go(func() { f.write(ctx, kind{stream: "stdout", text: "line", every: time.Second}) })
				taking.holds(t, 1)
				(<-taking)()
				taking.holds(t, 1)
				if end == "opening" {
					close(f.stopped)
				} else {
					unload()
				}
				writing.Wait()
				taking.holds(t, 1)
			})
		})
	}
}
