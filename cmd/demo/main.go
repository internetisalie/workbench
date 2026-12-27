// Command demo is the product: the one place that says which components and extensions
// there are, and what supplies each service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notesui"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/component"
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
func (s settings) table() []component.Row {
	const always = "the demo always keeps it in this process"
	rows := []component.Row{supply.InFile(work, s.work, always), supply.InFile(home, s.home, always)}
	if strings.HasPrefix(s.shared, "http://") || strings.HasPrefix(s.shared, "https://") {
		return append(rows, supply.FromServer(shared, s.shared, "-shared is an address", s.every))
	}
	return append(rows, supply.InFile(shared, s.shared, "-shared is a file"))
}

// extensions has one panel for each instance, and what loads the extension in Lua.
func extensions(w *workbench.Workbench, host *component.Host, s settings) []workbench.Extension {
	all := []workbench.Extension{scripts(w, host, s)}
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
				if view.State == component.Ready {
					return notesui.Trouble{}
				}
				return notesui.Trouble{State: string(view.State), Details: view.Reason}
			},
		}))
	}
	return all
}

// scripts loads the extension in Lua, and has commands to do so again and to unload it.
func scripts(w *workbench.Workbench, host *component.Host, s settings) workbench.Extension {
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

	table := component.NewPlan(s.table()...)
	if *plan {
		fmt.Print(table)
		return
	}
	if err := run(context.Background(), table, s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run shows the window until it is closed.
func run(ctx context.Context, table *component.Plan, s settings) (err error) {
	host, err := component.Start(ctx, table, component.Options{Name: "demo", Log: slog.NewTextHandler(os.Stderr, nil)})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, host.Close(ctx)) }()
	w := workbench.New(ctx, welcome{})
	defer w.Close()
	for _, ext := range extensions(w, host, s) {
		_ = w.Load(ext) // its panel shows the error
	}
	return gowaku.Run(gowaku.App{Title: "Workbench demo", Width: 1200, Height: 760, MinSize: workbench.MinSize, Home: w.Window()})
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
