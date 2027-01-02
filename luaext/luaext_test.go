package luaext_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/luaext"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	lua "github.com/internetisalie/golua/runtime"
	"golang.org/x/image/font/gofont/goregular"
)

func open(t *testing.T) (*workbench.Workbench, *gowakutest.Tester) {
	t.Helper()
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	t.Cleanup(w.Close)
	return w, gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Fonts: [][]byte{goregular.TTF}})
}

func shows(tt *gowakutest.Tester, part string) bool {
	_, ok := tt.FindFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, part) })
	return ok
}

const start = `local panel = workbench.panel{id = "main", title = "Script", icon = "M0 0L9 0L9 9Z", build = function(record) `

// The script says on which side its panel is, and the product where a broken one shows.
func TestSides(t *testing.T) {
	for source, right := range map[string]bool{
		`workbench.panel{id = "main", title = "Script", icon = "", side = "right", build = print}`: true,
		`workbench.panel{id = "main", title = "Script", icon = "", build = print}`:                 false,
		`(`: true,
	} {
		w, tt := open(t)
		_ = w.Load(luaext.New(luaext.Options{Name: "Script", Source: source, Side: workbench.Right}))
		tt.Settle()
		n, ok := tt.FindRole(semantics.RoleButton, "Script")
		if !ok || (n.Rect.X > 500) != right {
			t.Errorf("%s: wrong side\n%s", source, tt.Dump())
		}
	}
}

func TestEveryExtensionPoint(t *testing.T) {
	w, tt := open(t)
	news := make(chan struct{})
	err := w.Load(luaext.New(luaext.Options{
		Name: "Script",
		Modules: map[string]luaext.Module{"store": {"find": func(q string) []luaext.Row {
			return []luaext.Row{{"name": q + "1"}, {"name": q + "2"}}
		}}},
		Watch: func(ctx context.Context, changed func()) {
			select {
			case <-news:
				changed()
			case <-ctx.Done():
			}
		},
		Source: `
			local loud, size, word = workbench.setting("Loud", false), workbench.setting("Size", 2), workbench.setting("Word", "hm")
			` + start + `
				return {{text = "record " .. record}, {text = "see R7, " .. tostring(loud()) .. size() .. word(), owner = "Script"}} end}
			workbench.command{name = "Show script", run = function() panel.open("R1") end}
			workbench.link{pattern = "R[0-9]", targets = function(match, owner)
				if owner == "Script" then return {{extension = owner, panel = "main", record = match}} end end}
			workbench.changed(function() panel.count(#store.find("x")) end)`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	tt.Key(input.KeyP, input.ModControl|input.ModShift)
	tt.Type("script")
	tt.Key(input.KeyEnter, 0)
	if !shows(tt, "record R1") || !shows(tt, "see R7, false2.0hm") {
		t.Fatal(tt.Dump())
	}
	link, ok := tt.FindRole(semantics.RoleLink, "R7")
	if !ok || len(tt.FindAllFunc(func(n *gowakutest.Node) bool { return n.Role == semantics.RoleLink })) != 1 {
		t.Fatal(tt.Dump())
	}
	tt.TapAt(link.Rect.Center())
	if !shows(tt, "record R7") {
		t.Fatal(tt.Dump())
	}
	close(news)
	tt.WaitUntil(func() bool { n, ok := tt.FindRole(semantics.RoleButton, "Script"); return ok && n.Value == "2" }, 0)
	tt.Tap("Settings")
	tt.Tap("Loud")
	if !shows(tt, "see R7, true") {
		t.Fatal(tt.Dump())
	}
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
}

func TestScriptThatFailsIsContained(t *testing.T) {
	const forever = "while true do end"
	for name, c := range map[string]struct {
		source, reason string
		load           bool // whether Load reports it
	}{
		"syntax":       {"workbench.panel{", "Script", true},
		"start":        {`error("no luck")`, "no luck", true},
		"endless":      {forever, "limit of", true}, // of computing or of time, whichever comes first
		"memory":       {`local s = "x" while true do s = s .. s end`, "memory limit", true},
		"no title":     {`workbench.panel{id = "main", build = print}`, `"title" must be a string`, true},
		"no files":     {`io.open("x")`, "nil value", true},
		"no scripts":   {`dofile("/etc/passwd")`, "nil value", true},
		"pcall":        {`pcall(function() ` + forever + ` end)`, "limit of", true},
		"draw":         {start + `error("no pencil") end}`, "no pencil", false},
		"draw forever": {start + forever + ` end}`, "limit of", false},
		"draw nothing": {start + `end}`, "must return a list", false},
		"command":      {start + `return {} end} workbench.command{name = "Go", run = function() error("no go") end}`, "no go", false},
		"late":         {start + `return {} end} workbench.command{name = "Go", run = function() workbench.setting("x", 1) end}`, "only while", false},
		"rows":         {start + `local t = {} for i = 1, 1001 do t[i] = {text = ""} end return t end}`, "1001 rows are too many", false},
		"long text":    {start + `return {{text = ("x"):rep(200000)}, {text = ("x"):rep(200000)}} end}`, "more than 262144 bytes", false},
		"long title":   {`workbench.panel{id = "main", title = ("x"):rep(300000), icon = "", build = print}`, `"title" has more than 262144 bytes`, true},
		"long name":    {`workbench.command{name = ("x"):rep(300000), run = print}`, `"name" has more than 262144 bytes`, true},
		"long setting": {`workbench.setting(("x"):rep(300000), true)`, "more than 262144 bytes", true},
		"long default": {`workbench.setting("x", ("x"):rep(300000))`, "more than 262144 bytes", true},
		"long error":   {`error(("x"):rep(30000000))`, "xxx", true},
		"no text":      {start + `return {{owner = "x"}} end}`, `"text" must be a string`, false},
		"no build":     {`workbench.panel{id = "main", title = "x", icon = ""}`, `"build" must be a function`, true},
		"no id":        {`workbench.panel{title = "x", icon = "", build = print}`, `"id" must be a string`, true},
		"bad icon":     {`workbench.panel{id = "main", title = "x", icon = "nonsense", build = print}`, "parse svg path", true},
		"no table":     {`workbench.panel(1)`, "table", true},
		"no run":       {`workbench.command{name = "x"}`, `"run" must be a function`, true},
		"no name":      {`workbench.command{run = print}`, `"name" must be a string`, true},
		"no targets":   {`workbench.link{pattern = "x"}`, `"targets" must be a function`, true},
		"pattern":      {`workbench.link{pattern = "(", targets = print}`, "missing closing", true},
		"no default":   {`workbench.setting("Loud")`, `"Loud" needs a default`, true},
		"no title 2":   {`workbench.setting()`, "string", true},
		"changed":      {`workbench.changed(1)`, "callable", true},
		"no record": {start + `return {{text = "see R1"}} end}
			workbench.link{pattern = "R1", targets = function() return {{extension = "Script", panel = "main"}} end}`, `"record" must be a string`, false},
		"many targets": {start + `return {{text = "see R1"}} end}
			workbench.link{pattern = "R1", targets = function() local t = {} for i = 1, 1001 do t[i] = {} end return t end}`, "too many", false},
		"link": {start + `return {{text = "see R1"}} end}
			workbench.link{pattern = "R1", targets = function() error("no map") end}`, "no map", false},
	} {
		t.Run(name, func(t *testing.T) {
			w, tt := open(t)
			began := time.Now()
			if err := w.Load(luaext.New(luaext.Options{Name: "Script", Source: c.source})); (err != nil) != c.load {
				t.Fatalf("Load returned %v", err)
			}
			tt.Settle()
			if strings.Contains(c.source, `"Go"`) {
				tt.Key(input.KeyP, input.ModControl|input.ModShift)
				tt.Type("Go")
				tt.Key(input.KeyEnter, 0)
			}
			tt.Tap("Script")
			tt.WaitUntil(func() bool { return shows(tt, "Script has failed.") }, 0)
			if !shows(tt, c.reason) || !shows(tt, "home") {
				dump := tt.Dump()
				t.Fatal(dump[:min(len(dump), 4000)])
			}
			t.Log(time.Since(began))
		})
	}
}

// probe is a module through which a script says that it runs, and is told how to fail.
type probe struct {
	hits, atFault int
	armed         string
	news          func()
	ready         chan func()
}

func (p *probe) options(source string) luaext.Options {
	act := func(do func(string)) func(string) []luaext.Row {
		return func(question string) []luaext.Row { do(question); return nil }
	}
	return luaext.Options{Name: "Script", Source: source,
		Watch: func(ctx context.Context, changed func()) {
			p.ready <- changed
			<-ctx.Done()
		},
		Modules: map[string]luaext.Module{"probe": {
			"hit":   act(func(string) { p.hits++ }),
			"fault": act(func(string) { p.atFault = p.hits }),
			"panic": act(func(string) { p.atFault = p.hits; panic("probe panic") }),
			"news":  act(func(string) { p.news() }),
			"armed": func(fault string) []luaext.Row {
				if fault != p.armed {
					return nil
				}
				return []luaext.Row{{}}
			},
		}},
	}
}

const faulty = `
local left
local function body(side)
	probe.hit(side)
	if side == "left" then
		if #probe.armed("draw") > 0 then probe.news(""); probe.fault(""); error("no pencil") end
		if #probe.armed("limit") > 0 then probe.news(""); probe.fault(""); while true do end end
		if #probe.armed("panel row") > 0 then probe.fault(""); return {{owner = "x"}} end
	end
	return {{text = "see L1 on the " .. side, owner = "Script"}}
end
left = workbench.panel{id = "left", title = "Left", icon = "M0 0L9 0L9 9Z", build = function() return body("left") end}
workbench.panel{id = "right", title = "Right", icon = "M0 0L9 0L9 9Z", side = "right", build = function() return body("right") end}
workbench.command{name = "Go", run = function()
	probe.hit("")
	if #probe.armed("command") > 0 then probe.panic("") end
end}
workbench.link{pattern = "L1", targets = function()
	probe.hit("")
	if #probe.armed("target row") > 0 then probe.fault(""); return {{}} end
	return {{extension = "Script", panel = "left", record = "L1"}}
end}
workbench.changed(function()
	probe.hit("")
	if #probe.armed("callback") > 0 then probe.fault(""); error("bad news") end
	left.count(1)
end)`

func healthy() workbench.Extension {
	return workbench.Extension{Name: "Healthy", Start: func(l *workbench.Load) error {
		l.Panel(workbench.PanelOptions{ID: "main", Title: "Healthy", Icon: icons.File(),
			Build: func(string) gowaku.Widget { return l.Prose("", "see L1 here") }})
		return nil
	}}
}

// scripted is a window with the healthy extension and the faulty script, both panels of
// which have been drawn, and the news of which have come once.
type scripted struct {
	*probe
	t  *testing.T
	w  *workbench.Workbench
	tt *gowakutest.Tester
}

func newScripted(t *testing.T) *scripted {
	t.Helper()
	w, tt := open(t)
	s := &scripted{probe: &probe{ready: make(chan func(), 1)}, t: t, w: w, tt: tt}
	if err := w.Load(healthy()); err != nil {
		t.Fatal(err)
	}
	s.load()
	s.show("Healthy", "main")
	s.linked(true)
	s.showBoth()
	s.news()
	tt.WaitUntil(func() bool { n, ok := tt.FindRole(semantics.RoleButton, "Left"); return ok && n.Value == "1" }, 0)
	return s
}

func (s *scripted) load() {
	s.t.Helper()
	if err := s.w.Load(luaext.New(s.options(faulty))); err != nil {
		s.t.Fatal(err)
	}
	s.news = <-s.ready
}

func (s *scripted) show(extension, panel string) {
	s.t.Helper()
	if err := s.w.Open(extension, panel, ""); err != nil {
		s.t.Fatal(err)
	}
	s.tt.Settle()
}

func (s *scripted) linked(want bool) {
	s.t.Helper()
	if _, ok := s.tt.FindRole(semantics.RoleLink, "L1"); ok != want {
		s.t.Fatalf("a link to the script: %v\n%s", ok, s.tt.Dump())
	}
}

// showBoth opens both panels of the script, which are drawn in one frame.
func (s *scripted) showBoth() {
	s.t.Helper()
	for _, panel := range []string{"left", "right"} {
		if err := s.w.Open("Script", panel, ""); err != nil {
			s.t.Fatal(err)
		}
	}
	s.tt.Settle()
}

func (s *scripted) closeBoth() {
	s.tt.Tap("Close Left")
	s.tt.Tap("Close Right")
}

func (s *scripted) run(command string) {
	s.tt.Key(input.KeyP, input.ModControl|input.ModShift)
	s.tt.Type(command)
	s.tt.Key(input.KeyEnter, 0)
}

// meet makes the script fail in the way named.
func (s *scripted) meet(fault string) {
	switch fault {
	case "command":
		s.armed = fault
		s.run("Go")
	case "callback":
		s.armed = fault
		s.news()
	default: // while drawing
		s.closeBoth()
		s.armed = fault
		s.showBoth()
	}
}

// failed checks that nothing of the script runs, and that only what says so is left of it.
func (s *scripted) failed(reason string) {
	s.t.Helper()
	s.tt.WaitUntil(func() bool { return shows(s.tt, "Script has failed.") }, 0)
	s.closeBoth()
	s.showBoth()
	s.run("Go")
	s.tt.Key(input.KeyEscape, 0)
	s.news()
	s.tt.Settle()
	if s.hits != s.atFault || s.atFault == 0 {
		s.t.Fatalf("%d entries into the script, %d when it failed", s.hits, s.atFault)
	}
	n := len(s.tt.FindAll("Script has failed."))
	left, _ := s.tt.FindRole(semantics.RoleButton, "Left")
	if n != 2 || !shows(s.tt, reason) || left.Value != "" {
		s.t.Fatalf("%d panels say so, count %q\n%s", n, left.Value, s.tt.Dump())
	}
	s.show("Healthy", "main")
	s.linked(false)
}

// A script that fails is not called again, and takes with it only what is its own.
// loom:tc LDT-065-REQ#TC-32
func TestFailedScriptIsNotCalledAgain(t *testing.T) {
	for fault, reason := range map[string]string{
		"command": "probe panic", "callback": "bad news", "draw": "no pencil", "limit": "limit of",
		"panel row": `"text" must be a string`, "target row": `"extension" must be a string`,
	} {
		t.Run(fault, func(t *testing.T) {
			s := newScripted(t)
			s.meet(fault)
			s.failed(reason)
			s.w.Unload("Script")
			s.tt.Settle()
			if _, ok := s.tt.FindRole(semantics.RoleButton, "Left"); ok {
				t.Fatalf("something is left\n%s", s.tt.Dump())
			}
			s.armed = ""
			hits := s.hits
			s.load()
			s.showBoth()
			if s.hits == hits || !shows(s.tt, "see ") {
				t.Fatalf("it does not work again\n%s", s.tt.Dump())
			}
		})
	}
}

// A script that fails while it is loaded leaves nothing but its error.
// loom:tc LDT-065-REQ#TC-32
func TestScriptThatDoesNotLoadLeavesNothing(t *testing.T) {
	for name, source := range map[string]string{
		"syntax": "workbench.panel{",
		"registration": `workbench.panel{id = "main", title = "Good", icon = "", build = print}
			workbench.command{name = "Go"}`,
	} {
		t.Run(name, func(t *testing.T) {
			w, tt := open(t)
			if err := w.Load(healthy()); err != nil {
				t.Fatal(err)
			}
			if w.Load(luaext.New(luaext.Options{Name: "Script", Source: source})) == nil {
				t.Fatal("Load hides the error")
			}
			if err := w.Open("Healthy", "main", ""); err != nil {
				t.Fatal(err)
			}
			tt.Settle()
			if !shows(tt, "see L1 here") {
				t.Fatal(tt.Dump())
			}
		})
	}
}

// A script has the libraries that compute, and none that reach outside.
// loom:tc LDT-065-REQ#TC-32a
func TestScriptHasNoWayOut(t *testing.T) {
	const source = `
		if not (string and table and package) then error("a library is missing") end
		local denied = {io = io, os = os, debug = debug, go = go, runtime = runtime, dofile = dofile,
			loadfile = loadfile, collectgarbage = collectgarbage,
			["package.searchpath"] = package.searchpath, ["package.searchers"] = package.searchers}
		for name in pairs(denied) do error(name .. " is there") end`
	w, _ := open(t)
	if err := w.Load(luaext.New(luaext.Options{Name: "Script", Source: source})); err != nil {
		t.Fatal(err)
	}
}

// Each limit stops a script that the others let pass.
// loom:tc LDT-065-REQ#TC-32a
func TestEachLimitStopsAScript(t *testing.T) {
	production := *luaext.Limits
	t.Cleanup(func() { *luaext.Limits = production })
	relaxed := lua.RuntimeResources{Cpu: 1 << 40, Memory: 1 << 32, Millis: 60_000}
	pause := map[string]luaext.Module{"slow": {"pause": func(string) []luaext.Row {
		time.Sleep(5 * time.Millisecond) // the work that takes the time
		return nil
	}}}
	load := func(limits lua.RuntimeResources, source string) error {
		*luaext.Limits = limits
		w, _ := open(t)
		return w.Load(luaext.New(luaext.Options{Name: "Script", Source: source, Modules: pause}))
	}
	cpu, memory, millis := relaxed, relaxed, relaxed
	cpu.Cpu, memory.Memory, millis.Millis = production.Cpu, production.Memory, production.Millis
	for name, c := range map[string]struct {
		limits         lua.RuntimeResources
		source, reason string
	}{
		"CPU":    {cpu, `for i = 1, 10000000 do end`, fmt.Sprintf("CPU limit of %d exceeded", production.Cpu)},
		"memory": {memory, `local s = ("x"):rep(100 << 20)`, fmt.Sprintf("memory limit of %d exceeded", production.Memory)},
		"time": {millis, `for i = 1, 250 do slow.pause("") for j = 1, 5000 do end end`,
			fmt.Sprintf("time limit of %d exceeded", production.Millis)},
	} {
		t.Run(name, func(t *testing.T) {
			err := load(c.limits, c.source)
			if err == nil || !strings.Contains(err.Error(), c.reason) {
				t.Fatalf("got %v, want %q", err, c.reason)
			}
			t.Log(err)
			if err := load(relaxed, c.source); err != nil {
				t.Fatalf("with the limit relaxed: %v", err)
			}
		})
	}
}

// released counts how often a runtime released it.
type released int

func (r *released) ReleaseResources(*lua.UserData) { *r++ }

// Every loading's runtime is released once, and runs nothing afterwards.
// loom:tc LDT-065-REQ#TC-32b
func TestEveryRuntimeIsReleased(t *testing.T) {
	w, tt := open(t)
	p := &probe{ready: make(chan func(), 2)}
	runtimes := map[string]*released{"failing": new(released), "unloaded": new(released), "open": new(released)}
	stillHeld := errors.New("still held")
	load := func(name, source string) error {
		options := p.options(source)
		options.Name = name
		ext := luaext.Spied(options, runtimes[name])
		if name == "open" { // a release of its that fails, as a library's cleanup could
			start := ext.Start
			ext.Start = func(l *workbench.Load) error {
				workbench.OnEnd(l, func() error { return stillHeld })
				return start(l)
			}
		}
		return w.Load(ext)
	}
	if load("failing", `probe.hit("") error("no luck")`) == nil {
		t.Fatal("Load hides the error")
	}
	if n := *runtimes["failing"]; n != 1 {
		t.Fatalf("released %d times when it failed", n)
	}
	var news []func()
	for _, name := range []string{"unloaded", "open"} {
		if err := load(name, `workbench.changed(function() probe.hit("") end)`); err != nil {
			t.Fatal(err)
		}
		news = append(news, <-p.ready)
	}
	w.Unload("unloaded")
	news[0]()
	tt.Settle()
	w.Close()
	news[1]()
	tt.Settle()
	if err := workbench.Drain(t.Context(), w); !errors.Is(err, stillHeld) {
		t.Fatalf("Drain returns %v", err)
	}
	got := map[string]released{}
	for name, r := range runtimes {
		got[name] = *r
	}
	if want := map[string]released{"failing": 1, "unloaded": 1, "open": 1}; !maps.Equal(got, want) || p.hits != 1 {
		t.Fatalf("released %v, %d entries", got, p.hits)
	}
}
