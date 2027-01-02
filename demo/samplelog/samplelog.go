// Package samplelog is an extension that shows how a live source is shown with logs: its
// own source writes a line on stdout every second and one on stderr every five.
package samplelog

import (
	"context"
	"fmt"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/logs"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/paint"
)

const iconPath = "M4 5H20V7H4ZM4 11H20V13H4ZM4 17H14V19H4Z"

// source starts writing into lines and returns what ends it.
type source func(l *workbench.Load, lines *logs.Lines) (stop func())

// clock tells a source the time and when to write again.
type clock struct {
	now   func() time.Time
	every func(time.Duration) (ticks <-chan time.Time, stop func())
}

// New returns the extension, with its panel closed.
func New() workbench.Extension {
	return extension(sample(clock{now: time.Now, every: func(d time.Duration) (<-chan time.Time, func()) {
		ticker := time.NewTicker(d)
		return ticker.C, ticker.Stop
	}}))
}

func extension(open source) workbench.Extension {
	return workbench.Extension{Name: "Sample log", Side: workbench.Right, Start: func(l *workbench.Load) error {
		icon, err := paint.ParseSVGPath(iconPath)
		if err != nil {
			return fmt.Errorf("the icon of the sample log: %w", err)
		}
		log := logs.New(l, func(lines *logs.Lines) func() { return open(l, lines) })
		l.Panel(workbench.PanelOptions{ID: "log", Title: "Sample log", Icon: icon, Side: workbench.Right,
			Build: func(string) gowaku.Widget { return workbench.Fill{Child: log.View()} }})
		return nil
	}}
}

// kind is one sort of line of the sample source.
type kind struct {
	stream, text string
	every        time.Duration
}

// poster hands work to the window's goroutine, as a workbench.Load does.
type poster interface{ Update(func()) }

// feed writes the lines of one opening.
type feed struct {
	window  poster
	lines   *logs.Lines
	stopped chan struct{}
	clock   clock
}

func sample(c clock) source {
	return func(l *workbench.Load, lines *logs.Lines) func() {
		f := feed{window: l, lines: lines, stopped: make(chan struct{}), clock: c}
		lines.Ready()
		for _, k := range []kind{
			{stream: "stdout", text: "Sample line", every: time.Second},
			{stream: "stderr", text: "Sample warning", every: 5 * time.Second},
		} {
			l.Go(func(ctx context.Context) { f.write(ctx, k) })
		}
		return func() { close(f.stopped) }
	}
}

// write hands over a line at once and then one each time the clock says, each once the
// window has taken the one before, until the opening or the loading ends.
func (f feed) write(ctx context.Context, k kind) {
	ticks, stop := f.clock.every(k.every)
	defer stop()
	taken := make(chan struct{}, 1)
	for n := 1; ; n++ {
		line := fmt.Appendf(nil, "%s %s %d\n", f.clock.now().UTC().Format(time.RFC3339Nano), k.text, n)
		f.window.Update(func() {
			f.lines.Write(k.stream, line)
			taken <- struct{}{}
		})
		if !wait(ctx, f.stopped, taken) || !wait(ctx, f.stopped, ticks) {
			return
		}
	}
}

// wait waits for next, and reports false if the loading or the opening ends first.
func wait[T any](ctx context.Context, stopped <-chan struct{}, next <-chan T) bool {
	select {
	case <-next:
		return true
	case <-ctx.Done():
		return false
	case <-stopped:
		return false
	}
}
