package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notesui"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/interact"
)

const (
	work   = "Work"
	home   = "Home"
	shared = "Shared"
)

// instance is one instance of the notes, as the window knows it.
type instance struct {
	name    string
	notes   notes.Notes
	trouble func() notesui.Trouble
}

// view is what the window shows.
type view struct {
	instances []instance
	script    string // a file, or empty for the built-in one
	every     time.Duration
	quit      func() // closes the window
}

// show has the window with the extensions until it is closed, and then closes the
// workbench, while the components are still there. The window closes once ctx ends, which
// does not reach what still saves then.
func (p program) show(ctx context.Context, v view) (err error) {
	w := workbench.New(context.WithoutCancel(ctx), welcome{})
	c := &closer{w: w, after: func() <-chan time.Time { return p.after(patience) }, stderr: p.stderr}
	defer func() { // also if the window never opened
		c.close()
		err = errors.Join(err, c.err)
	}()
	for _, ext := range extensions(ctx, w, v) {
		_ = w.Load(ext) // its panel shows the error
	}
	return p.window(v, c.app())
}

// extensions has one panel for each instance, and what loads the extension in Lua.
func extensions(ctx context.Context, w *workbench.Workbench, v view) []workbench.Extension {
	all := []workbench.Extension{scripts(ctx, w, v)}
	picture := map[string]*paint.Path{work: icons.Document(), home: icons.Home(), shared: shareIcon()}
	for i, in := range v.instances {
		side := workbench.Left
		if in.name == shared {
			side = workbench.Right
		}
		all = append(all, notesui.New(notesui.Options{
			Instance: in.name, Icon: picture[in.name], Notes: in.notes, Side: side, Every: v.every,
			Shortcut: interact.Shortcut{Key: input.Key1 + input.KeyCode(i), Modifiers: input.ModControl},
			Trouble:  in.trouble,
		}))
	}
	return all
}

// scripts loads the extension in Lua, and has commands to do so again and to unload it. It
// closes the window once ctx ends.
func scripts(ctx context.Context, w *workbench.Workbench, v view) workbench.Extension {
	var instances []noteslua.Instance
	for _, in := range v.instances {
		instances = append(instances, noteslua.Instance{Name: in.name, Notes: in.notes})
	}
	load := func() {
		source := noteslua.Script
		if v.script != "" {
			content, err := os.ReadFile(v.script)
			if err != nil {
				source = fmt.Sprintf("error(%q)", err) // its panel shows it
			} else {
				source = string(content)
			}
		}
		w.Unload(noteslua.Name)
		_ = w.Load(noteslua.New(source, v.every, instances...)) // its panel shows the error
	}
	return workbench.Extension{Name: "Scripts", Start: func(l *workbench.Load) error {
		l.Command(workbench.Command{Name: "Load links to notes", Run: load})
		l.Command(workbench.Command{Name: "Unload links to notes", Run: func() { w.Unload(noteslua.Name) }})
		l.Update(load) // once the window is there
		l.Go(func(loaded context.Context) {
			select {
			case <-ctx.Done():
				l.Update(v.quit) // which waits for the window
			case <-loaded.Done():
			}
		})
		return nil
	}}
}

// shareIcon is three points, one linked to the other two. The toolkit has no such icon.
func shareIcon() *paint.Path {
	path, err := paint.ParseSVGPath("M5.58 11.23L17.58 4.73L18.42 6.27L6.42 12.77Z M6.42 11.23L18.42 17.73L17.58 19.27L5.58 12.77Z" +
		"M3 12a3 3 0 0 1 6 0a3 3 0 0 1 -6 0Z M15 5.5a3 3 0 0 1 6 0a3 3 0 0 1 -6 0Z M15 18.5a3 3 0 0 1 6 0a3 3 0 0 1 -6 0Z")
	if err != nil {
		panic(err) // the text above is wrong
	}
	return path
}

// patience is how long closing may take before the demo says that it is not done.
const patience = 10 * time.Second

var errOverrun = errors.New("closing took more than ten seconds")

// closer closes the workbench once, and says so if that takes longer than it should.
type closer struct {
	w      *workbench.Workbench
	after  func() <-chan time.Time // fires once closing has taken too long
	stderr io.Writer
	closed bool
	err    error // of the closing
}

// app is the window of the demo. Closing it closes the workbench while the window's
// goroutine is still there.
func (c *closer) app() gowaku.App {
	return gowaku.App{Title: "Workbench demo", Width: 1200, Height: 760, MinSize: workbench.MinSize, Home: c.w.Window(), OnClose: c.close}
}

// close saves what is unsaved and waits for all that still runs, however long that takes.
func (c *closer) close() {
	if c.closed {
		return
	}
	c.closed = true
	over, finished, late := c.after(), make(chan struct{}), false
	var watcher sync.WaitGroup
	watcher.Go(func() {
		defer func() {
			if v := recover(); v != nil {
				slog.Error("Reporting a slow shutdown failed", "panic", v)
			}
		}()
		select {
		case <-over:
			late = true
			fmt.Fprintln(c.stderr, "shutdown incomplete")
		case <-finished:
		}
	})
	c.w.Close()
	c.err = workbench.Drain(context.Background(), c.w)
	close(finished)
	watcher.Wait()
	if late {
		c.err = errors.Join(c.err, errOverrun)
	}
}

type welcome struct{ gowaku.StatelessBase }

func (welcome) Build(ctx gowaku.BuildContext) gowaku.Widget {
	th, control := basic.ThemeOf(ctx), "Ctrl"
	if runtime.GOOS == "darwin" {
		control = "Cmd"
	}
	return basic.Center{Child: basic.VStack(
		basic.Text{Content: "Workbench demo", Style: th.Text.LargeTitle},
		basic.Text{Content: fmt.Sprintf("%[1]s+1, 2 and 3 open the notes. %[1]s+Shift+P finds every command.", control)},
	)}
}
