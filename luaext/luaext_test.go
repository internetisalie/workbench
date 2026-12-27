package luaext_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/luaext"

	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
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
		"endless":      {forever, "CPU limit", true},
		"memory":       {`local s = "x" while true do s = s .. s end`, "memory limit", true},
		"no title":     {`workbench.panel{id = "main", build = print}`, `"title" must be a string`, true},
		"no files":     {`io.open("x")`, "nil value", true},
		"no scripts":   {`dofile("/etc/passwd")`, "missing flags", true},
		"pcall":        {`pcall(function() ` + forever + ` end)`, "CPU limit", true},
		"draw":         {start + `error("no pencil") end}`, "no pencil", false},
		"draw forever": {start + forever + ` end}`, "CPU limit", false},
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
