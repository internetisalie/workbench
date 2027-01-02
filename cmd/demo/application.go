package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	appnotebooks "github.com/internetisalie/workbench/demo/app/notebooks"
	"github.com/internetisalie/workbench/demo/app/storage"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notebooks"
	"github.com/internetisalie/workbench/demo/notes/notesui"
	"github.com/internetisalie/workbench/demo/notes/supply"

	"code.internetisalie.net/glimmer/cli"
	"code.internetisalie.net/glimmer/config"
	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
	"github.com/bankai-tensei/gowaku"
	"github.com/spf13/cobra"
)

// program is what one run of the demo talks to.
type program struct {
	stdout, stderr io.Writer
	window         func(view, gowaku.App) error // has the window until it is closed
	quit           func()                       // closes it, from any goroutine
	every          time.Duration                // between two looks at a server and at health
	// after fires once closing has taken too long. It is called when closing begins.
	after func(time.Duration) <-chan time.Time
}

// run does what args ask for. An interrupt or SIGTERM closes the window, and a second one
// ends the process at once.
func (p program) run(ctx context.Context, args []string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	root := p.root()
	root.Command().SetArgs(args)
	return cli.Run(ctx, root)
}

// flagValues are the flags of the demo's own, as they were given.
type flagValues struct{ database, shared, script string }

// root is the command line: the demo, and inspect.
func (p program) root() *cli.Root {
	root, given := cli.NewRoot("demo"), &flagValues{}
	command := root.Command()
	command.Short = "Show the demo"
	command.FParseErrWhitelist = cobra.FParseErrWhitelist{} // a flag that is not known is an error
	command.Args = cobra.NoArgs
	command.SetOut(p.stdout)
	command.SetErr(p.stderr)
	flags := command.PersistentFlags()
	flags.StringVar(&given.database, "db", "", "file of the database, instead of the setting storage.path (default notes.db)")
	flags.StringVar(&given.shared, "shared", "http://127.0.0.1:7070", "address of the notes server of Shared, or local")
	flags.StringVar(&given.script, "script", "", "file of a script to use instead of the built-in links to notes")
	command.RunE = p.action(given, launch)
	command.AddCommand(&cobra.Command{
		Use: "inspect", Short: "Print what supplies each service, and start nothing",
		Args: cobra.NoArgs, RunE: p.action(given, inspect),
	})
	return root
}

// action builds the application that the command line asks for, and does do with it.
func (p program) action(given *flagValues, do func(*cobra.Command, application) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) (err error) {
		chosen, err := choose(cmd, *given)
		if err != nil {
			return err
		}
		built, err := p.build(chosen)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, built.observer.Close(context.WithoutCancel(cmd.Context()))) }()
		return do(cmd, built)
	}
}

// choices are what the command line asks for.
type choices struct {
	overrides map[string]string // of settings
	server    string            // of the notes of Shared, or empty to keep them in the database
	script    string            // a file, or empty for the built-in one
	profile   string
	debug     bool
}

var errShared = errors.New("give local, or the http or https address of a server")

// choose reads the command line. It refuses what cannot be right, before anything is made.
func choose(cmd *cobra.Command, given flagValues) (choices, error) {
	server, err := serverOf(given.shared)
	if err != nil {
		return choices{}, err
	}
	chosen := choices{server: server, script: given.script}
	if cmd.Flags().Changed("db") {
		chosen.overrides = map[string]string{"storage.path": given.database}
	}
	var profileErr, debugErr error
	chosen.profile, profileErr = cmd.Flags().GetString("profile")
	chosen.debug, debugErr = cmd.Flags().GetBool("debug")
	return chosen, errors.Join(profileErr, debugErr)
}

// serverOf returns the address that shared names, or nothing for local.
func serverOf(shared string) (string, error) {
	if shared == "local" {
		return "", nil
	}
	address, err := url.Parse(shared)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Hostname() == "" {
		return "", fmt.Errorf("--shared %q: %w", shared, errShared)
	}
	return shared, nil
}

// load says where the settings come from, beside the files and the environment.
func (c choices) load() []config.LoadOptionsFunc {
	return []config.LoadOptionsFunc{
		config.LoadOptionSource(cli.NewProfileSource(&cli.GlobalOptions{Profile: c.profile})),
		config.LoadOptionOverrides(c.overrides),
	}
}

func (c choices) logLevel() slog.Level {
	if c.debug {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// graph is what the components are made of.
type graph struct {
	observer *observe.Observer
	server   string // of the notes of Shared, or empty to keep them in the database
	every    time.Duration
}

// placements are the components of the demo: the database of the application, a child for
// the notebooks in it, and one for the notes on a server. more joins the notebooks' child.
func (g graph) placements(more ...inject.Placement) []inject.Placement {
	local := append([]inject.Placement{g.observer.NewModule(), appnotebooks.Module}, more...)
	all := []inject.Placement{g.observer.NewModule(), storage.Module, inject.Child("notes", local...)}
	if g.server != "" {
		all = append(all, inject.Child("shared", g.observer.NewModule(), supply.FromServer(g.server, g.every)))
	}
	return all
}

// application is the components of one run, and the command that has the window.
type application struct {
	observer *observe.Observer
	built    *config.Application
	command  inject.Command
}

// build describes the application. It constructs nothing.
func (p program) build(c choices) (application, error) {
	observer := observe.New(slog.NewTextHandler(p.stderr, &slog.HandlerOptions{Level: c.logLevel()}))
	parts := graph{observer: observer, server: c.server, every: p.every}.placements()
	built, err := config.NewApplication("demo", c.load(), parts...)
	if err != nil {
		return application{}, errors.Join(err, observer.Close(context.Background()))
	}
	s := supplies{
		observer: observer, container: built.Container(),
		view: view{script: c.script, every: p.every, quit: p.quit},
	}
	return application{observer: observer, built: built, command: s.command(c.server != "", p.show)}, nil
}

// inspect prints what supplies each service. It loads no settings and constructs nothing.
func inspect(cmd *cobra.Command, a application) error {
	plan := a.built.Container().Plan(a.command)
	_, err := fmt.Fprint(cmd.OutOrStdout(), plan)
	return errors.Join(plan.Err(), err)
}

// launch loads the settings, starts the components, has the window, and stops them.
func launch(cmd *cobra.Command, a application) error {
	return a.built.Run(cmd.Context(), a.command)
}

// localChildren are the children the command uses when every note is in the database.
type localChildren struct {
	Notes *inject.Handle[*notebooks.API] `inject:"notes"`
}

// remoteChildren are the children the command uses when Shared is on a server.
type remoteChildren struct {
	Notes  *inject.Handle[*notebooks.API] `inject:"notes"`
	Shared *inject.Handle[notes.Notes]    `inject:"shared"`
}

// supplies makes the instances that the window shows from the running components.
type supplies struct {
	observer  *observe.Observer
	container *inject.Container
	view      view // without its instances
}

// command has the window on the instances. It runs once the components do. A child that
// could not start does not keep it from running.
func (s supplies) command(remote bool, show func(context.Context, view) error) inject.Command {
	if !remote {
		return inject.Command{Name: "local", Run: func(ctx context.Context, children localChildren) error {
			v := s.view
			v.instances = append(s.own(children.Notes), s.instance(shared, "notes", book(children.Notes, "shared")))
			return show(ctx, v)
		}}
	}
	return inject.Command{Name: "remote", Run: func(ctx context.Context, children remoteChildren) error {
		v := s.view
		server := supply.Of(children.Shared, func(n notes.Notes) notes.Notes { return n })
		v.instances = append(s.own(children.Notes), s.instance(shared, "shared", server))
		return show(ctx, v)
	}}
}

// own returns the instances that are always in the database.
func (s supplies) own(handle *inject.Handle[*notebooks.API]) []instance {
	return []instance{
		s.instance(work, "notes", book(handle, "work")),
		s.instance(home, "notes", book(handle, "home")),
	}
}

// instance is an instance of the notes, with the trouble of the child that supplies it.
func (s supplies) instance(name, child string, service notes.Notes) instance {
	return instance{name: name, notes: service, trouble: func() notesui.Trouble {
		node := supply.Health(s.observer, s.container, child)
		if node.State == observe.Ready {
			return notesui.Trouble{}
		}
		return notesui.Trouble{State: string(node.State), Details: node.Reason}
	}}
}

// book is one notebook of the running component.
func book(handle *inject.Handle[*notebooks.API], name string) notes.Notes {
	return supply.Of(handle, func(api *notebooks.API) notes.Notes { return api.Book(name) })
}
