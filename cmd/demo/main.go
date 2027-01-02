// Command demo is the product: the one place that says which components and extensions
// there are, and what supplies each service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notesui"
	"github.com/internetisalie/workbench/demo/notes/supply"
	"github.com/internetisalie/workbench/demo/samplelog"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/interact"
)

// settings are what the user chooses when starting the demo.
type settings struct {
	work, home, shared string
	script             string // a file, or empty for the one built in
	every              time.Duration
}

const (
	work   = "Work"
	home   = "Home"
	shared = "Shared"
)

// table decides what stands behind each service.
func (s settings) table() []supply.Row {
	const always = "the demo always keeps it in this process"
	rows := []supply.Row{supply.InFile(work, s.work, always), supply.InFile(home, s.home, always)}
	if strings.HasPrefix(s.shared, "http://") || strings.HasPrefix(s.shared, "https://") {
		return append(rows, supply.FromServer(shared, s.shared, "-shared is an address", s.every))
	}
	return append(rows, supply.InFile(shared, s.shared, "-shared is a file"))
}

// extensions has one panel for each instance, what loads the extension in Lua, and the
// sample log. The window closes once quit ends.
func extensions(quit context.Context, w *workbench.Workbench, host *supply.Host, s settings) []workbench.Extension {
	all := []workbench.Extension{scripts(quit, w, host, s)}
	picture := map[string]*paint.Path{work: icons.Document(), home: icons.Home(), shared: shareIcon()}
	for i, instance := range []string{work, home, shared} {
		side := workbench.Left
		if instance == shared {
			side = workbench.Right
		}
		all = append(all, notesui.New(notesui.Options{
			Instance: instance, Icon: picture[instance], Notes: supply.Of(host, instance), Side: side, Every: s.every,
			Shortcut: interact.Shortcut{Key: input.Key1 + input.KeyCode(i), Modifiers: input.ModControl},
			Trouble: func() notesui.Trouble {
				view := supply.Health(host, instance)
				if view.State == observe.Ready {
					return notesui.Trouble{}
				}
				return notesui.Trouble{State: string(view.State), Details: view.Reason}
			},
		}))
	}
	return append(all, samplelog.New())
}

// scripts loads the extension in Lua, and has commands to do so again and to unload it. It
// closes the window once quit ends.
func scripts(quit context.Context, w *workbench.Workbench, host *supply.Host, s settings) workbench.Extension {
	var instances []noteslua.Instance
	for _, name := range []string{work, home, shared} {
		instances = append(instances, noteslua.Instance{Name: name, Notes: supply.Of(host, name)})
	}
	load := func() {
		source := noteslua.Script
		if s.script != "" {
			content, err := os.ReadFile(s.script)
			if err != nil {
				source = fmt.Sprintf("error(%q)", err) // its panel shows it
			} else {
				source = string(content)
			}
		}
		w.Unload(noteslua.Name)
		_ = w.Load(noteslua.New(source, s.every, instances...)) // its panel shows the error
	}
	return workbench.Extension{Name: "Scripts", Start: func(l *workbench.Load) error {
		l.Command(workbench.Command{Name: "Load links to notes", Run: load})
		l.Command(workbench.Command{Name: "Unload links to notes", Run: func() { w.Unload(noteslua.Name) }})
		l.Update(load) // once the window is there
		l.Go(func(ctx context.Context) {
			select {
			case <-quit.Done():
				l.Update(gowaku.Quit) // which waits for the window
			case <-ctx.Done():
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

func main() {
	var s settings
	flag.StringVar(&s.work, "work", "work.notes", "file of the notes of Work")
	flag.StringVar(&s.home, "home", "home.notes", "file of the notes of Home")
	flag.StringVar(&s.shared, "shared", "http://127.0.0.1:7070", "address of the server, or file, of the notes of Shared")
	flag.StringVar(&s.script, "script", "", "file of a script to use instead of the built-in links to notes")
	plan := flag.Bool("plan", false, "print what supplies each service, and start nothing")
	flag.Parse()
	s.every = 2 * time.Second

	if *plan {
		if err := printPlan(s.table()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(context.Background(), s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// printPlan plans the same rows as declared children, which can be planned without
// starting anything. Children added with NewChild cannot.
func printPlan(rows []supply.Row) error {
	o := observe.New(nil)
	parts := []inject.Placement{o.NewModule()}
	for _, row := range rows {
		parts = append(parts, inject.Child(row.Instance, o.NewModule(), row.Module))
	}
	app, err := inject.NewContainer("demo", parts...)
	if err != nil {
		return errors.Join(err, o.Close(context.Background()))
	}
	p := app.Plan(inject.Command{Name: "window", Run: func(context.Context, struct {
		Work   *inject.Handle[notes.Notes] `inject:"Work"`
		Home   *inject.Handle[notes.Notes] `inject:"Home"`
		Shared *inject.Handle[notes.Notes] `inject:"Shared"`
	}) error {
		return nil
	}})
	fmt.Print(p)
	return errors.Join(p.Err(), o.Close(context.Background()))
}

// run shows the window until it is closed, by the user or by an interrupt or SIGTERM.
func run(ctx context.Context, s settings) (err error) {
	// The signal closes the window. It does not reach what still saves then.
	quit, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(quit, stop) // so that a second signal ends the process at once
	host, err := supply.Start(ctx, "demo", slog.NewTextHandler(os.Stderr, nil), s.table()...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, host.Close(ctx)) }()
	return show(ctx, quit, host, s)
}

// show has the window with the extensions until it is closed, and then closes the
// workbench, while the suppliers are still there.
func show(ctx, quit context.Context, host *supply.Host, s settings) (err error) {
	w := workbench.New(ctx, welcome{})
	c := &closer{w: w, after: func() <-chan time.Time { return time.After(patience) }, stderr: os.Stderr}
	defer func() { // also if the window never opened
		c.close()
		err = errors.Join(err, c.err)
	}()
	for _, ext := range extensions(quit, w, host, s) {
		_ = w.Load(ext) // its panel shows the error
	}
	return gowaku.Run(c.app())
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
