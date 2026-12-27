package workbench_test

import (
	"math/rand/v2"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/internetisalie/workbench"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/markdown"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"golang.org/x/image/font/gofont/goregular"
)

// page is an extension that shows one text.
type page struct {
	load        *workbench.Load
	owner, text string
}

func (p *page) extension() workbench.Extension {
	return workbench.Extension{Name: "Page", Start: func(l *workbench.Load) error {
		p.load = l
		l.Panel(workbench.PanelOptions{ID: "main", Title: "Page", Icon: icons.File(), Side: workbench.Right,
			Build: func(string) gowaku.Widget { return l.Prose(p.owner, p.text) }})
		return nil
	}}
}

func (p *page) show(tt *gowakutest.Tester, owner, text string) {
	p.load.Update(func() { p.owner, p.text = owner, text })
	tt.Settle()
}

// linking is an extension that links what pattern finds to the panels of others.
func linking(name, pattern string, to ...string) workbench.Extension {
	return workbench.Extension{Name: name, Start: func(l *workbench.Load) error {
		l.Link(workbench.Link{Pattern: regexp.MustCompile(pattern), Targets: func(match, owner string) []workbench.Target {
			var targets []workbench.Target
			for _, extension := range to {
				targets = append(targets, workbench.Target{Extension: extension, Panel: "main", Record: match, Label: extension})
			}
			return targets
		}})
		return nil
	}}
}

func links(tt *gowakutest.Tester) []string {
	var labels []string
	for _, n := range tt.FindAllFunc(func(n *gowakutest.Node) bool { return n.Role == semantics.RoleLink }) {
		labels = append(labels, n.Label)
	}
	return labels
}

func tapLink(t *testing.T, tt *gowakutest.Tester, label string) {
	t.Helper()
	tt.TapAt(link(t, tt, label).Rect.Center())
}

func link(t *testing.T, tt *gowakutest.Tester, label string) *gowakutest.Node {
	t.Helper()
	n, ok := tt.FindRole(semantics.RoleLink, label)
	if !ok {
		t.Fatalf("no link %q\n%s", label, tt.Dump())
	}
	return n
}

// Proof 12, for any record. The other half, with notes, is in package noteslua.
func TestLinkKeepsItsTarget(t *testing.T) {
	a, b, p := new(records), new(records), new(page)
	w, tt := open(t, a.extension("A", workbench.Left), b.extension("B", workbench.Left), p.extension(), linking("Links", `R\d`, "A", "B"))
	tt.Tap("Page")
	for name, change := range map[string]func(){
		"another owner":  func() { p.owner = "B" },
		"another text":   func() { p.text = "now R2" },
		"links unloaded": func() { w.Unload("Links") },
		"links replaced": func() {
			w.Unload("Links")
			if err := w.Load(linking("Links", `R\d`, "A", "B")); err != nil {
				t.Fatal(err)
			}
		},
		"target unloaded": func() { w.Unload("A") },
		"target replaced": func() {
			w.Unload("A")
			if err := w.Load(a.extension("A", workbench.Left)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		w.Unload("Links")
		w.Unload("A")
		for _, ext := range []workbench.Extension{a.extension("A", workbench.Left), linking("Links", `R\d`, "A", "B")} {
			if err := w.Load(ext); err != nil {
				t.Fatal(err)
			}
		}
		p.show(tt, "A", "see R1")
		tt.PressAt(link(t, tt, "R1").Rect.Center())
		change()
		p.load.Update(func() {})
		tt.Settle()
		tt.Release()
		tt.Settle()
		for _, panel := range []string{"Close A", "Close B"} {
			if _, ok := tt.Find(panel); ok {
				t.Errorf("%s: the old press opened something\n%s", name, tt.Dump())
			}
		}
	}

	if w.Load(linking("Again", `R\d`, "A", "B")) != nil {
		t.Fatal("cannot load")
	}
	p.show(tt, "B", "see R1")
	tapLink(t, tt, "R1")
	sees(t, tt, "B shows R1", true)
	sees(t, tt, "Close A", false)
}

// A link that was worked out before its target went, and is followed before the next frame.
func TestLinkToWhatIsGoneOpensNothing(t *testing.T) {
	for _, gone := range []string{"A", "Links"} {
		a, p := new(records), new(page)
		w, tt := open(t, a.extension("A", workbench.Left), p.extension(), linking("Links", `R\d`, "A"))
		tt.Tap("Page")
		p.show(tt, "", "see R1")
		tt.PressAt(link(t, tt, "R1").Rect.Center())
		w.Unload(gone)
		tt.Release()
		tt.Settle()
		sees(t, tt, "Close A", false)
	}
}

func TestNoLinkToWhatHasFailed(t *testing.T) {
	a, p := new(records), new(page)
	var target *workbench.Load
	ext := a.extension("A", workbench.Left)
	start := ext.Start
	ext.Start = func(l *workbench.Load) error { target = l; return start(l) }
	_, tt := open(t, ext, p.extension(), linking("Links", `R\d`, "A"))
	tt.Tap("Page")
	p.show(tt, "", "see R1")
	link(t, tt, "R1")
	target.Update(func() { panic("no luck") })
	tt.Settle()
	if got := links(tt); len(got) != 0 {
		t.Fatalf("links %q", got)
	}
}

func TestLinkWithSeveralPlacesAsks(t *testing.T) {
	a, b, p := new(records), new(records), new(page)
	w, tt := open(t, a.extension("A", workbench.Left), b.extension("B", workbench.Left), p.extension(), linking("Links", `R\d`, "A", "B"))
	tt.Tap("Page")
	p.show(tt, "", "see R1")
	tapLink(t, tt, "R1")
	sees(t, tt, "R1 is in:", true)
	tapLink(t, tt, "R1") // puts the question away
	sees(t, tt, "R1 is in:", false)
	tapLink(t, tt, "R1")
	sees(t, tt, "Close A", false)
	sees(t, tt, "Close B", false)
	tapLink(t, tt, "B")
	sees(t, tt, "B shows R1", true)
	sees(t, tt, "R1 is in:", false)

	b.panel.Close()
	tapLink(t, tt, "R1")
	tt.PressAt(link(t, tt, "B").Rect.Center())
	w.Unload("B")
	tt.Settle()
	tt.Release()
	sees(t, tt, "R1 is in:", false)
	tapLink(t, tt, "R1") // only A is left, so there is nothing to ask
	sees(t, tt, "A shows R1", true)

	p.show(tt, "B", "see R1") // whose owner is gone: A is no replacement
	if got := links(tt); len(got) != 0 {
		t.Fatalf("links %q", got)
	}
}

func TestLinksAreFoundInProseOnly(t *testing.T) {
	a, p := new(records), new(page)
	_, tt := open(t, a.extension("A", workbench.Left), p.extension(),
		linking("Long", `R\d+ part \d`, "A"), linking("Links", `R\d+`, "A"), linking("Late", `\d part \d and`, "A"))
	tt.Tap("Page")
	for source, want := range map[string][]string{
		"see R1, R2.":                         {"R1", "R2"},
		"**R1** and *R2*, _R3_ ~~R4~~.":       {"R1", "R2", "R3", "R4"},
		"# R1\n\n- R2\n- [ ] R3\n\n> R4":      {"R1", "R2", "R3", "R4"},
		"| a | b |\n|---|---|\n| R1 | `R2` |": {"R1"},
		"`R1` and ``a ` R2`` and R3":          {"R3"},
		"```\nR1\n```\nR2\n\n    R3":          {"R2"},
		"[R1](x) [see R2][y] ![R3](z) <https://x.test/R4> https://x.test/R5 R6\n\n[y]: z": {"R1", "see R2", "https://x.test/R4", "https://x.test/R5", "R6"},
		"<code>R1</code>\n\n<pre>\nR2\n</pre>\n\nR3":                                      {"R3"},
		`\R1 !R2 [x]R3 a**R4**b R5`:                                                       {"R5"},
		"[R1] (R2) \"R3\"":                                                                {"R1", "R2", "R3"},
		"R1 part 2 and R3":                                                                {"R1 part 2", "R3"}, // the first, then the longest
		"![a R1](x) R2":                                                                   {"R2"},
		"R1 a://x":                                                                        {"R1"},
		"nothing":                                                                         nil,
		"R1! R2& R3&#50; \\R4 !R5 ]R6":                                                    {"R1"},
		"R1\\ R2":                                                                         {"R1", "R2"},
		"*R1* __R2__ ~R3~ ***R4*** _*R5*_":                                                {"R1", "R2", "R3"},
		"a*R1* a_R2 a~~R3~~":                                                              nil,
		"*R1*. *R2*, *R3*; *R4*: *R5*? *R6*! *R7*b":                                       {"R1", "R2", "R3", "R4", "R5"},
		"www.x.test/R1 a@R2 a://R3 R4,www. a/R5":                                          {"www.x.test/R1", "R5"},
		"a <b>R1</b>\n\nR2\n\n<div>\nR3\n</div>":                                          {"R2"},
		"| a |\n|---|\n| <b>x</b> |\n| R1 |\n\nR2":                                        nil,
		"| ` | `R1` |\n|---|---|\n| R2 | b |":                                             {"R2"},
		"***R1":                                                                           nil,
		"R1*** R2":                                                                        {"R2"},
		"~~R1~~ ``R2`` R3\n\n~~~\nR4\n~~~\n":                                              {"R1", "R3"},
	} {
		p.show(tt, "", source)
		if got := links(tt); !slices.Equal(got, want) {
			t.Errorf("%q has the links %q, want %q", source, got, want)
		}
	}
}

// What a pattern finds has to be plain, too.
func TestMatchesWithMarksAreNoLinks(t *testing.T) {
	a, p := new(records), new(page)
	_, tt := open(t, a.extension("A", workbench.Left), p.extension(), linking("Links", `x[^x]*x|_a_|`, "A"), workbench.Extension{Name: "Empty", Start: func(l *workbench.Load) error {
		l.Link(workbench.Link{Pattern: regexp.MustCompile(``), Targets: func(match, _ string) []workbench.Target {
			t.Errorf("asked for %q", match)
			return nil
		}})
		return nil
	}})
	tt.Tap("Page")
	for source, want := range map[string][]string{
		"xax x-_-x xa bx ":              {"xax", "x-_-x", "xa bx"},
		"b_a_ c":                        nil,
		"x[x x]x x~x x!x x|x x>x x\\-x": nil,
	} {
		p.show(tt, "", source)
		if got := links(tt); !slices.Equal(got, want) {
			t.Errorf("%q has the links %q, want %q", source, got, want)
		}
	}
}

// The same text can lead to different places, by which extension recognises it where.
func TestSameTextOfTwoExtensions(t *testing.T) {
	a, b, p := new(records), new(records), new(page)
	_, tt := open(t, a.extension("A", workbench.Left), b.extension("B", workbench.Left), p.extension(),
		linking("Second", `R\d`, "B"), linking("First", `\bR\d`, "A"))
	tt.Tap("Page")
	p.show(tt, "", "xR1 and R1 and [mine](link:R1)")
	both := tt.FindAllRole(semantics.RoleLink, "R1")
	if len(both) != 2 {
		t.Fatal(tt.Dump())
	}
	tapLink(t, tt, "mine")
	sees(t, tt, "Close A", false)
	sees(t, tt, "Close B", false)
	tt.TapAt(both[0].Rect.Center())
	sees(t, tt, "B shows R1", true)
	tt.TapAt(both[1].Rect.Center()) // both know it, and First comes before Second
	sees(t, tt, "A shows R1", true)
}

func TestLongTextIsSearchedUpToAParagraph(t *testing.T) {
	a, p := new(records), new(page)
	_, tt := open(t, a.extension("A", workbench.Left), p.extension(), linking("Links", `R\d+`, "A"))
	tt.Tap("Page")
	const limit = 64 << 10
	filler := func(n int) string { return strings.Repeat("a b ", n/4+1)[:n] }
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"across the limit": {"R1\n \n" + filler(limit-7) + "R12", []string{"R1"}},
		"two before it":    {"R1\n\nR2\n\n" + filler(limit), []string{"R1", "R2"}},
		"one paragraph":    {"R1 " + filler(limit), nil},
		"just fits":        {"R1 " + filler(limit-6) + "R12", []string{"R1", "R12"}},
	} {
		if name == "across the limit" && c.text[:limit][limit-2:] != "R1" {
			t.Fatal("the text is not cut where it should be")
		}
		p.show(tt, "", c.text)
		if got := links(tt); !slices.Equal(got, c.want) {
			t.Errorf("%s: links %q, want %q", name, got, c.want)
		}
	}
}

// texts returns what a reader sees of a tree.
func texts(tt *gowakutest.Tester) string {
	var all []string
	for _, n := range tt.FindAllFunc(func(n *gowakutest.Node) bool { return n.Role == semantics.RoleText || n.Role == semantics.RoleHeading }) {
		all = append(all, n.Label)
	}
	return strings.Join(all, "\n")
}

// Links do not change what a text says, here for texts put together at random. The parsers of
// the toolkit and of this package still disagree about one such text in 9,000.
func TestLinksLeaveTheTextAsItIs(t *testing.T) {
	a, p := new(records), new(page)
	w := workbench.New(t.Context(), basic.SizedBox{})
	for _, ext := range []workbench.Extension{a.extension("A", workbench.Left), p.extension(), linking("Links", `R\d`, "A")} {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	options := gowakutest.Options{Width: 1000, Fonts: [][]byte{goregular.TTF}}
	pieces := []string{"R1", "R2", " R3 ", "a", " ", " ", "\n", "\n\n", "`", "``", "\n```\n", "\n~~~\n", "*", "**", "_", "~~", "[", "]", "(", ")", "](x)", "[y]: z\n",
		"!", "\\", "<b>", "</b>", "<", ">", "\n> ", "\n- ", "\n1. ", "    ", "\t", "# ", "\n---\n", "|", "\n|---|\n", "&amp;", ":", ".", "https://", "あ"}
	random := rand.New(rand.NewPCG(1, 2))
	for range 600 {
		var source strings.Builder
		for range 1 + random.IntN(14) {
			source.WriteString(pieces[random.IntN(len(pieces))])
		}
		plain := source.String()
		t.Run("", func(t *testing.T) {
			before := texts(gowakutest.New(t, markdown.Markdown{Source: plain}, options))
			after := texts(gowakutest.New(t, p.load.Prose("", plain), options))
			if before != after {
				t.Errorf("%q\n shows %q\n not   %q", plain, after, before)
			}
		})
	}
}

func TestCopyGivesTheOriginalText(t *testing.T) {
	a, p := new(records), new(page)
	_, tt := open(t, a.extension("A", workbench.Left), p.extension(), linking("Links", `R\d`, "A"))
	tt.Tap("Page")
	const original = "see R1 and R2."
	p.show(tt, "", original)
	if len(links(tt)) != 2 {
		t.Fatal(tt.Dump())
	}
	n, _ := tt.Find(original)
	tt.TapAt(n.Rect.Origin())
	tt.Key(input.KeyA, input.ModControl)
	tt.Key(input.KeyC, input.ModControl)
	if got := tt.Clipboard(); got != original {
		t.Fatalf("copied %q", got)
	}
}

func TestFailingLinkIsContained(t *testing.T) {
	p, asked := new(page), 0
	_, tt := open(t, p.extension(), workbench.Extension{Name: "Links", Start: func(l *workbench.Load) error {
		l.Link(workbench.Link{Pattern: regexp.MustCompile(`R\d`), Targets: func(string, string) []workbench.Target { asked++; panic("no map") }})
		return nil
	}})
	tt.Tap("Page")
	p.show(tt, "", "see R1, R2 and R3")
	if asked != 1 {
		t.Fatalf("asked %d times after a failure", asked)
	}
	p.show(tt, "", "see R1")
	sees(t, tt, "see R1", true)
	tt.Tap("Links")
	tt.WaitUntil(func() bool { return containing(tt, "no map") }, 0)
	sees(t, tt, "see R1", true)
}

// Proof 9, the half about the workbench. The other half is in package main of the demo.
func TestWorkbenchImportsNoExtension(t *testing.T) {
	const self = "github.com/internetisalie/workbench"
	out, err := exec.Command("go", "list", "-deps", self, self+"/luaext").Output()
	if err != nil {
		t.Fatal(err)
	}
	for path := range strings.FieldsSeq(string(out)) {
		if strings.HasPrefix(path, self) && path != self && path != self+"/luaext" || strings.Contains(path, "glimmer") {
			t.Errorf("the workbench imports %s", path)
		}
	}
}
