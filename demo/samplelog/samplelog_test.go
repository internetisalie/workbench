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

func TestTheSampleLogWritesOnBothStreams(t *testing.T) {
	h := newHands()
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	if err := w.Load(extension(sample(h.clock()))); err != nil {
		t.Fatal(err)
	}
	tt := gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Height: 600, Fonts: [][]byte{goregular.TTF, gomono.TTF}})
	shows := func(text string) {
		t.Helper()
		tt.WaitUntil(func() bool {
			_, ok := tt.FindFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, text) })
			return ok
		}, 0)
	}
	tt.Tap("Sample log")
	shows("15:04:05.000  stdout  Sample line 1")
	shows("15:04:05.000  stderr  Sample warning 1")
	h.seconds <- time.Time{}
	shows("stdout  Sample line 2")
	h.fiveSeconds <- time.Time{}
	shows("stderr  Sample warning 2")

	tt.Tap("Close Sample log")
	tt.Settle()
	for range 2 {
		<-h.stopped
	}
	tt.Tap("Sample log")
	shows("stdout  Sample line 1")
	w.Unload("Sample log")
	w.Close()
	if err := workbench.Drain(t.Context(), w); err != nil {
		t.Fatal(err)
	}
}

// The source says that it is open before its first line is there.
func TestTheSampleLogSaysThatItIsOpen(t *testing.T) {
	held, release := newHands().clock(), make(chan struct{})
	every := held.every
	held.every = func(d time.Duration) (<-chan time.Time, func()) {
		<-release
		return every(d)
	}
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	if err := w.Load(extension(sample(held))); err != nil {
		t.Fatal(err)
	}
	tt := gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Height: 600, Fonts: [][]byte{goregular.TTF, gomono.TTF}})
	tt.Tap("Sample log")
	if _, ok := tt.Find("No logs"); !ok {
		t.Fatal(tt.Dump())
	}
	close(release)
	w.Close()
	if err := workbench.Drain(t.Context(), w); err != nil {
		t.Fatal(err)
	}
}

// Another extension in the same window has the same viewer, with its own lines and filter.
func TestAnotherExtensionHasTheSameViewer(t *testing.T) {
	written := map[string]*logs.Lines{}
	of := func(name string) source {
		return func(_ *workbench.Load, lines *logs.Lines) func() {
			written[name] = lines
			return nil
		}
	}
	other := workbench.Extension{Name: "Other", Start: func(l *workbench.Load) error {
		log := logs.New(l, func(lines *logs.Lines) func() { return of("Other")(l, lines) })
		l.Panel(workbench.PanelOptions{ID: "log", Title: "Other", Icon: icons.File(),
			Build: func(string) gowaku.Widget { return workbench.Fill{Child: log.View()} }})
		return nil
	}}
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	for _, ext := range []workbench.Extension{extension(of("Sample log")), other} {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	tt := gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Height: 600, Fonts: [][]byte{goregular.TTF, gomono.TTF}})
	for _, name := range []string{"Sample log", "Other"} {
		tt.Tap(name)
		written[name].Write("stdout", []byte("line of "+name+"\n"))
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
		tt.Tap("Close " + name)
	}
}

// window keeps what it is handed until the test runs it.
type window chan func()

func (w window) Update(fn func()) { w <- fn }

// A source writes its next line only once the window has taken the one before, and stops
// waiting when its opening or its loading ends.
func TestTheSourceWaitsForTheWindow(t *testing.T) {
	for _, end := range []string{"opening", "loading"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, unload := context.WithCancel(t.Context())
				defer unload()
				taking := make(window, 10)
				ticks := make(chan time.Time, 2)
				ticks <- time.Time{}
				ticks <- time.Time{}
				f := feed{window: taking, lines: &logs.Lines{}, stopped: make(chan struct{}), clock: clock{
					now:   time.Now,
					every: func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} },
				}}
				var writing sync.WaitGroup
				writing.Go(func() { f.write(ctx, kind{stream: "stdout", text: "line", every: time.Second}) })
				handed := func(want int) {
					t.Helper()
					synctest.Wait()
					if got := len(taking); got != want {
						t.Fatalf("%d lines wait for the window, want %d", got, want)
					}
				}
				handed(1)
				(<-taking)()
				handed(1)
				if end == "opening" {
					close(f.stopped)
				} else {
					unload()
				}
				writing.Wait()
				handed(1)
			})
		})
	}
}
