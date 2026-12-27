// Package luaext makes a workbench extension out of a Lua script, which is loaded while the
// application runs. The script registers what it has through the global workbench, at the
// same extension points as an extension in Go:
//
//	local panel = workbench.panel{id = "main", title = "Title", icon = "M…", side = "right",
//		build = function(record) return {{owner = "Work", text = "Some *Markdown*"}} end}
//	workbench.command{name = "Show it", run = function() panel.open("") end}
//	workbench.link{pattern = "R[0-9]+", targets = function(match, owner)
//		return {{extension = "Work", panel = "main", record = match, label = "Work"}} end}
//	local loud = workbench.setting("Loud", false) -- loud() is the value
//	workbench.changed(function() panel.count(#store.all()) end) -- a module has news
//
// A script has no files, network or processes. What else it may ask for, the product gives
// it as modules. A script that fails, or that computes for too long, fails like any other
// extension: the workbench calls all of it, so nothing in it can end the program.
package luaext

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"

	"github.com/internetisalie/workbench"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/internetisalie/golua/lib/base"
	"github.com/internetisalie/golua/lib/mathlib"
	"github.com/internetisalie/golua/lib/packagelib"
	"github.com/internetisalie/golua/lib/stringlib"
	"github.com/internetisalie/golua/lib/tablelib"
	"github.com/internetisalie/golua/lib/utf8lib"
	lua "github.com/internetisalie/golua/runtime"
)

// Options describe an extension in Lua.
type Options struct {
	Name, Source string
	// Modules are global tables of functions beside the workbench. They run on the
	// window's goroutine, also while it is drawn, so they must be quick and have no effect.
	Modules map[string]Module
	// Watch, if set, calls changed whenever a module has something new, until ctx ends.
	Watch func(ctx context.Context, changed func())
}

// Module has functions that answer a question with rows.
type Module map[string]func(question string) []Row

// Row is a table with these fields in Lua.
type Row map[string]string

// Every call into the script may use this much.
var limits = lua.RuntimeResources{Cpu: 5_000_000, Memory: 64 << 20}

const safe = lua.ComplyCpuSafe | lua.ComplyMemSafe | lua.ComplyTimeSafe | lua.ComplyIoSafe

// New returns the extension. Each loading of it runs the script afresh.
func New(options Options) workbench.Extension {
	return workbench.Extension{Name: options.Name, Start: func(l *workbench.Load) error {
		s := &script{load: l, lua: lua.New(os.Stderr)}
		base.Load(s.lua)
		for _, library := range []packagelib.Loader{stringlib.LibLoader, tablelib.LibLoader, mathlib.LibLoader, utf8lib.LibLoader} {
			table, _ := library.Load(s.lua)
			s.lua.SetEnv(s.lua.GlobalEnv(), library.Name, table)
		}
		s.provide(options.Modules)
		err := s.limited(func(t *lua.Thread) error {
			chunk, err := s.lua.LoadFromSourceOrCode(options.Name, []byte(options.Source), "t", lua.TableValue(s.lua.GlobalEnv()), true)
			if err == nil {
				_, err = lua.Call1(t, lua.FunctionValue(chunk))
			}
			return err
		})
		s.started = true
		if err == nil && options.Watch != nil {
			l.Go(func(ctx context.Context) { options.Watch(ctx, func() { l.Update(s.changed) }) })
		}
		return err
	}}
}

// script belongs to the window's goroutine.
type script struct {
	load      *workbench.Load
	lua       *lua.Runtime
	started   bool
	listeners []lua.Value
}

func (s *script) limited(fn func(*lua.Thread) error) error {
	t := s.lua.MainThread()
	_, err := t.CallContext(lua.RuntimeContextDef{HardLimits: limits, RequiredFlags: safe}, func() error { return fn(t) })
	return err
}

// call runs a function of the script. It panics if that fails; the workbench, which is
// always below on the stack, takes the extension down then.
func (s *script) call(fn lua.Value, args ...string) lua.Value {
	var result lua.Value
	err := s.limited(func(t *lua.Thread) (err error) {
		values := make([]lua.Value, len(args))
		for i, arg := range args {
			values[i] = lua.StringValue(arg)
		}
		result, err = lua.Call1(t, fn, values...)
		return err
	})
	if err != nil {
		panic(err)
	}
	return result
}

func (s *script) changed() {
	for _, fn := range s.listeners {
		s.call(fn)
	}
}

// provide sets the globals of the script.
func (s *script) provide(modules map[string]Module) {
	for name, module := range modules {
		table := lua.NewTable()
		for name, answer := range module {
			s.function(table, name, 1, func(c *lua.GoCont) (lua.Value, error) {
				question, _ := c.Arg(0).TryString()
				rows := lua.NewTable()
				for i, row := range answer(question) {
					fields := lua.NewTable()
					for key, value := range row {
						s.lua.SetEnv(fields, key, lua.StringValue(value))
					}
					s.lua.SetTable(rows, lua.IntValue(int64(i+1)), lua.TableValue(fields))
				}
				return lua.TableValue(rows), nil
			})
		}
		s.lua.SetEnv(s.lua.GlobalEnv(), name, lua.TableValue(table))
	}
	host := lua.NewTable()
	for name, register := range map[string]func(*lua.GoCont) (lua.Value, error){
		"panel": s.panel, "command": s.command, "link": s.link, "setting": s.setting,
		"changed": func(c *lua.GoCont) (lua.Value, error) {
			_, err := c.CallableArg(0)
			s.listeners = append(s.listeners, c.Arg(0))
			return lua.NilValue, err
		},
	} {
		s.function(host, name, 2, func(c *lua.GoCont) (lua.Value, error) {
			if s.started {
				return lua.NilValue, errors.New("workbench." + name + " works only while the script is loaded")
			}
			return register(c)
		})
	}
	s.lua.SetEnv(s.lua.GlobalEnv(), "workbench", lua.TableValue(host))
}

// function puts a function of Go into a table. Its arguments are always there, but may be nil.
func (s *script) function(table *lua.Table, name string, args int, fn func(*lua.GoCont) (lua.Value, error)) {
	s.lua.SetEnvGoFunc(table, name, func(t *lua.Thread, c *lua.GoCont) (lua.Cont, error) {
		result, err := fn(c)
		if err != nil {
			return nil, err
		}
		return c.PushingNext1(t.Runtime, result), nil
	}, args, false).SolemnlyDeclareCompliance(safe)
}

func (s *script) panel(c *lua.GoCont) (lua.Value, error) {
	f, err := fieldsOf(c)
	if err != nil {
		return lua.NilValue, err
	}
	build := f.function("build")
	options := workbench.PanelOptions{ID: f.text("id"), Title: f.text("title"), Build: func(record string) gowaku.Widget {
		return s.view(s.call(build, record))
	}}
	if f.table.Get(lua.StringValue("side")).Equals(lua.StringValue("right")) {
		options.Side = workbench.Right
	}
	icon, err := paint.ParseSVGPath(f.text("icon"))
	if err = errors.Join(f.err, err); err != nil {
		return lua.NilValue, err
	}
	options.Icon = icon
	p := s.load.Panel(options)
	handle := lua.NewTable()
	s.function(handle, "open", 1, func(c *lua.GoCont) (lua.Value, error) {
		record, _ := c.Arg(0).TryString()
		p.Open(record)
		return lua.NilValue, nil
	})
	s.function(handle, "count", 1, func(c *lua.GoCont) (lua.Value, error) {
		n, err := c.IntArg(0)
		if err == nil {
			p.SetCount(int(n))
		}
		return lua.NilValue, err
	})
	return lua.TableValue(handle), nil
}

// view shows what a panel's build function returned: a list of texts with their owners.
func (s *script) view(result lua.Value) gowaku.Widget {
	list, ok := result.TryTable()
	if !ok {
		panic(errors.New("build must return a list of texts"))
	}
	var texts []gowaku.Widget
	for i := int64(1); i <= list.Len(); i++ {
		f := fields{table: tableOf(list.Get(lua.IntValue(i)))}
		texts = append(texts, s.load.Prose(f.optional("owner"), f.text("text")))
		if f.err != nil {
			panic(f.err)
		}
	}
	return basic.Scroll{Child: basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space12, Children: texts}}
}

func (s *script) command(c *lua.GoCont) (lua.Value, error) {
	f, err := fieldsOf(c)
	if err != nil {
		return lua.NilValue, err
	}
	run := f.function("run")
	s.load.Command(workbench.Command{Name: f.text("name"), Run: func() { s.call(run) }})
	return lua.NilValue, f.err
}

func (s *script) link(c *lua.GoCont) (lua.Value, error) {
	f, err := fieldsOf(c)
	if err != nil {
		return lua.NilValue, err
	}
	targets := f.function("targets")
	pattern, err := regexp.Compile(f.text("pattern"))
	if err = errors.Join(f.err, err); err != nil {
		return lua.NilValue, err
	}
	s.load.Link(workbench.Link{Pattern: pattern, Targets: func(match, owner string) []workbench.Target {
		list := tableOf(s.call(targets, match, owner))
		var found []workbench.Target
		for i := int64(1); i <= list.Len(); i++ {
			f := fields{table: tableOf(list.Get(lua.IntValue(i)))}
			found = append(found, workbench.Target{
				Extension: f.text("extension"), Panel: f.text("panel"), Record: f.text("record"), Label: f.optional("label"),
			})
			if f.err != nil {
				panic(f.err)
			}
		}
		return found
	}})
	return lua.NilValue, nil
}

func (s *script) setting(c *lua.GoCont) (lua.Value, error) {
	title, err := c.StringArg(0)
	if err != nil {
		return lua.NilValue, err
	}
	var value func() lua.Value
	initial := c.Arg(1)
	if v, ok := initial.TryBool(); ok {
		setting := workbench.Declare(s.load, title, v)
		value = func() lua.Value { return lua.BoolValue(setting.Value()) }
	} else if v, ok := initial.TryString(); ok {
		setting := workbench.Declare(s.load, title, v)
		value = func() lua.Value { return lua.StringValue(setting.Value()) }
	} else if v, ok := lua.ToFloat(initial); ok {
		setting := workbench.Declare(s.load, title, v)
		value = func() lua.Value { return lua.FloatValue(setting.Value()) }
	} else {
		return lua.NilValue, fmt.Errorf("the setting %q needs a default", title)
	}
	handle := lua.NewTable()
	s.function(handle, "value", 0, func(*lua.GoCont) (lua.Value, error) { return value(), nil })
	return handle.Get(lua.StringValue("value")), nil
}

// fields reads the fields of a table and keeps the first error.
type fields struct {
	table *lua.Table
	err   error
}

func fieldsOf(c *lua.GoCont) (*fields, error) {
	table, err := c.TableArg(0)
	return &fields{table: table}, err
}

func (f *fields) get(name, kind string, ok func(lua.Value) bool) lua.Value {
	value := f.table.Get(lua.StringValue(name))
	if !ok(value) && f.err == nil {
		f.err = fmt.Errorf("the field %q must be a %s", name, kind)
	}
	return value
}

func (f *fields) text(name string) string {
	value, _ := f.get(name, "string", func(v lua.Value) bool { _, ok := v.TryString(); return ok }).TryString()
	return value
}

func (f *fields) function(name string) lua.Value {
	return f.get(name, "function", func(v lua.Value) bool { _, ok := v.TryCallable(); return ok })
}

func (f *fields) optional(name string) string {
	value, _ := f.table.Get(lua.StringValue(name)).TryString()
	return value
}

// tableOf returns an empty table in place of anything else.
func tableOf(v lua.Value) *lua.Table {
	if table, ok := v.TryTable(); ok {
		return table
	}
	return lua.NewTable()
}
