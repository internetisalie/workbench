package logs_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/logs"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

const windowHeight = 600

// screen is what the reader sees.
type screen struct{ tt *gowakutest.Tester }

// reader is what the reader does with the wheel.
type reader struct{ screen }

// feed is an extension with a viewer; the test is its source.
type feed struct {
	reader
	log             *logs.Log
	lines           *logs.Lines // of the latest opening
	opened, stopped int
}

func (f *feed) open(lines *logs.Lines) func() {
	f.lines, f.opened = lines, f.opened+1
	return func() { f.stopped++ }
}

func (f *feed) extension(name string) workbench.Extension {
	return extension(name, func(l *workbench.Load) { f.log = logs.New(l, f.open) }, func() gowaku.Widget { return f.log.View() })
}

// extension has one panel, named as itself, that view fills.
func extension(name string, start func(*workbench.Load), view func() gowaku.Widget) workbench.Extension {
	return workbench.Extension{Name: name, Start: func(l *workbench.Load) error {
		start(l)
		l.Panel(workbench.PanelOptions{ID: "log", Title: name, Icon: icons.File(),
			Build: func(string) gowaku.Widget { return workbench.Fill{Child: view()} }})
		return nil
	}}
}

func show(t *testing.T, exts ...workbench.Extension) *gowakutest.Tester {
	t.Helper()
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	for _, ext := range exts {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	return gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Height: windowHeight,
		Fonts: [][]byte{goregular.TTF, gomono.TTF}})
}

// viewer is a feed whose panel is open.
func viewer(t *testing.T) *feed {
	t.Helper()
	f := &feed{}
	f.tt = show(t, f.extension("Logs"))
	f.tt.Tap("Logs")
	return f
}

// write hands over each text as a line of stream.
func (f *feed) write(stream string, texts ...string) {
	for _, text := range texts {
		f.lines.Write(stream, []byte(text+"\n"))
	}
	f.tt.Settle()
}

func numbered(from, to int) []string {
	var texts []string
	for i := from; i <= to; i++ {
		texts = append(texts, fmt.Sprintf("line %d", i))
	}
	return texts
}

// built returns the rows there are, in view or not.
func (s *screen) built() []*gowakutest.Node {
	return s.tt.FindAllFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, "line ") })
}

// visible returns the rows that are whole below the toolbar and above the end of the panel.
func (s *screen) visible(t *testing.T) []*gowakutest.Node {
	t.Helper()
	filter, ok := s.tt.Find("Filter logs")
	if !ok {
		t.Fatal(s.tt.Dump())
	}
	var rows []*gowakutest.Node
	for _, n := range s.built() {
		if n.Rect.Y >= filter.Rect.Y+filter.Rect.H && n.Rect.Y+n.Rect.H <= windowHeight-12 {
			rows = append(rows, n)
		}
	}
	if len(rows) == 0 {
		t.Fatalf("no row is in view\n%s", s.tt.Dump())
	}
	return rows
}

func (s *screen) sees(t *testing.T, label string, want bool) {
	t.Helper()
	if _, ok := s.tt.Find(label); ok != want {
		t.Fatalf("%q is shown: %v, want %v\n%s", label, ok, want, s.tt.Dump())
	}
}

func (s *screen) disabled(t *testing.T, label string, want bool) {
	t.Helper()
	n, ok := s.tt.Find(label)
	if !ok || (n.State&semantics.Disabled != 0) != want {
		t.Fatalf("%q: there %v, want disabled %v\n%s", label, ok, want, s.tt.Dump())
	}
}

// atEnd fails unless last is the last line in view and there is nothing to jump to.
func (s *screen) atEnd(t *testing.T, last string) {
	t.Helper()
	rows := s.visible(t)
	if got := rows[len(rows)-1].Label; got != last {
		t.Fatalf("the last line in view is %q, want %q", got, last)
	}
	s.disabled(t, "Jump to latest", true)
}

// middle is a place among the rows.
func (r *reader) middle(t *testing.T) geom.Offset {
	t.Helper()
	rows := r.visible(t)
	return rows[len(rows)/2].Rect.Center()
}

// scroll turns the wheel by notches, toward the top if positive, and lets it come to rest.
func (r *reader) scroll(t *testing.T, notches float32) {
	t.Helper()
	r.tt.ScrollAt(r.middle(t), 0, notches, 0)
}

// turn turns the wheel by one notch and runs the first frame of the motion.
func (r *reader) turn(t *testing.T, notch float32) {
	t.Helper()
	r.tt.Tree().DispatchPointer(core.PointerEvent{Kind: core.PointerScroll, Pos: r.middle(t), Scroll: geom.Offset{Y: notch}})
	r.tt.Advance(16 * time.Millisecond)
}

// stays fails unless the row with label is at y.
func (r *reader) stays(t *testing.T, label string, y float32) {
	t.Helper()
	n, ok := r.tt.Find(label)
	if !ok {
		t.Fatalf("%q is gone\n%s", label, r.tt.Dump())
	}
	if n.Rect.Y != y {
		t.Fatalf("%q is at %v, want %v\n%s", label, n.Rect.Y, y, r.tt.Dump())
	}
}

func TestTheReaderReadsTimesAndStreams(t *testing.T) {
	f := viewer(t)
	f.write("stdout", "2027-01-02T15:04:05Z one")
	f.write("stderr", "2027-01-02T15:04:06+01:00 two")
	f.write("stdout", "three")
	f.sees(t, "15:04:05.000  stdout  one", true)
	f.sees(t, "14:04:06.000  stderr  two", true)
	f.sees(t, "              stdout  three", true)

	f.tt.Tap("Hide timestamps")
	f.sees(t, "stdout  one", true)
	f.sees(t, "stderr  two", true)
	f.sees(t, "15:04:05.000  stdout  one", false)
	f.tt.Tap("Show timestamps")
	f.sees(t, "15:04:05.000  stdout  one", true)
}

func TestLinesWithoutTimeOrStreamHaveNoColumn(t *testing.T) {
	f := viewer(t)
	f.write("", "bare")
	f.sees(t, "bare", true)
	f.sees(t, "Hide timestamps", false)
	f.sees(t, "Show timestamps", false)
}

// A selection of rows is copied row by row, each with its time and stream.
func TestASelectionOfRowsIsCopied(t *testing.T) {
	f := viewer(t)
	f.write("stdout", "2027-01-02T15:04:05Z one")
	f.write("stderr", "2027-01-02T15:04:06Z two\tafter a tab")
	first, _ := f.tt.Find("15:04:05.000  stdout  one")
	second, _ := f.tt.Find("15:04:06.000  stderr  two    after a tab")
	from := geom.Offset{X: first.Rect.X, Y: first.Rect.Center().Y}
	f.tt.DragAt(from, geom.Offset{X: second.Rect.X + second.Rect.W, Y: second.Rect.Center().Y})
	f.tt.Key(input.KeyC, input.ModControl)
	const want = "15:04:05.000  stdout  one\n15:04:06.000  stderr  two    after a tab"
	if got := f.tt.Clipboard(); got != want {
		t.Fatalf("copied %q, want %q", got, want)
	}
}

// Rows are in a monospace font, and the stream of a line on stderr has another colour.
func TestRowsAreMonospaceAndStderrStandsOut(t *testing.T) {
	f := viewer(t)
	f.write("stdout", "iiiiiiiiii")
	f.write("stderr", "wwwwwwwwww")
	picture := f.tt.Screenshot()
	row := func(label string) (width float32, warm bool) {
		n, ok := f.tt.Find(label)
		if !ok {
			t.Fatal(f.tt.Dump())
		}
		for y := int(n.Rect.Y); y < int(n.Rect.Y+n.Rect.H); y++ {
			for x := int(n.Rect.X); x < int(n.Rect.X+n.Rect.W); x++ {
				c := picture.NRGBAAt(x, y)
				warm = warm || int(c.R)-int(c.B) > 60
			}
		}
		return n.Rect.W, warm
	}
	narrow, plain := row("stdout  iiiiiiiiii")
	wide, warned := row("stderr  wwwwwwwwww")
	if narrow != wide || plain || !warned {
		t.Fatalf("widths %v and %v, coloured %v and %v", narrow, wide, plain, warned)
	}
}

func TestANewFilterOpensAtTheEnd(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 200)...)
	f.scroll(t, 100)
	f.tt.Tap("Filter logs")
	f.tt.Type("line 1")
	f.atEnd(t, "line 199")
}

// switcher shows one log or the other at the same place.
type switcher struct {
	gowaku.StatefulBase
	logs [2]*logs.Log
}

type switcherState struct {
	gowaku.StateOf[switcher]
	shown int
}

func (switcher) CreateState() gowaku.State { return &switcherState{} }

func (s *switcherState) Build(gowaku.BuildContext) gowaku.Widget {
	return basic.Column{Cross: layout.CrossStretch, Children: []gowaku.Widget{
		control.Button{Label: "Other source", OnPress: func() { s.SetState(func() { s.shown = 1 - s.shown }) }},
		basic.Expanded{Child: s.Widget().logs[s.shown].View()},
	}}
}

// A view that takes the place of another's opens its own source, and stops the other.
func TestAViewOfAnotherLogOpensItsSource(t *testing.T) {
	var first, second feed
	var both switcher
	tt := show(t, extension("Logs", func(l *workbench.Load) {
		both.logs = [2]*logs.Log{logs.New(l, first.open), logs.New(l, second.open)}
	}, func() gowaku.Widget { return both }))
	tt.Tap("Logs")
	tt.Tap("Other source")
	if got := []int{first.opened, first.stopped, second.opened, second.stopped}; !slices.Equal(got, []int{1, 1, 1, 0}) {
		t.Fatalf("opened and stopped %v", got)
	}
}

// Scrolled up, a selection is still there after more lines have arrived.
func TestASelectionSurvivesNewLines(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 200)...)
	f.scroll(t, 3)
	rows := f.visible(t)
	first, second := rows[2], rows[3]
	f.tt.DragAt(geom.Offset{X: first.Rect.X, Y: first.Rect.Center().Y},
		geom.Offset{X: second.Rect.X + second.Rect.W, Y: second.Rect.Center().Y})
	f.write("", numbered(201, 300)...)
	f.tt.Key(input.KeyC, input.ModControl)
	want := first.Label + "\n" + second.Label
	if got := f.tt.Clipboard(); got != want {
		t.Fatalf("copied %q, want %q", got, want)
	}
}

// The filter is taken as it is written. Copy logs takes the text of every matching line, as
// it came, also of those that are not in view.
func TestTheReaderFiltersAndCopies(t *testing.T) {
	f := viewer(t)
	f.write("stdout", "2027-01-02T15:04:05Z got [a.*]\tfirst", "2027-01-02T15:04:05Z got aXbc", "nothing")
	f.tt.Tap("Filter logs")
	f.tt.Type("[A.*]")
	f.sees(t, "15:04:05.000  stdout  got [a.*]    first", true)
	f.sees(t, "15:04:05.000  stdout  got aXbc", false)
	f.sees(t, "              stdout  nothing", false)

	want := []string{"got [a.*]\tfirst"}
	for i := 1; i <= 100; i++ {
		f.write("stderr", fmt.Sprintf("line %d [a.*]", i))
		want = append(want, fmt.Sprintf("line %d [a.*]", i))
	}
	f.write("stderr", "line 101 without it")
	f.sees(t, "              stderr  line 101 without it", false)
	f.atEnd(t, "              stderr  line 100 [a.*]")
	f.tt.Tap("Copy logs")
	if got := f.tt.Clipboard(); got != strings.Join(want, "\n") {
		t.Fatalf("copied %q, want %q", got, strings.Join(want, "\n"))
	}
}

func TestTheReaderClears(t *testing.T) {
	f := viewer(t)
	f.write("", "first")
	f.tt.Tap("Filter logs")
	f.tt.Type("absent")
	f.sees(t, "No matches", true)
	f.disabled(t, "Copy logs", true)
	f.tt.Key(input.KeyA, input.ModControl)
	f.tt.Key(input.KeyBackspace, 0)
	f.sees(t, "first", true)
	f.disabled(t, "Copy logs", false)

	f.tt.Tap("Clear logs")
	f.sees(t, "first", false)
	f.sees(t, "No logs", true)
	f.disabled(t, "Copy logs", true)
	f.write("", "next")
	f.sees(t, "next", true)
	f.sees(t, "No logs", false)
}

// However many lines there are, about a view of rows is built.
func TestOnlyTheRowsInViewAreBuilt(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 2000)...)
	f.atEnd(t, "line 2000")
	inView, built := len(f.visible(t)), len(f.built())
	if built < inView || built > inView+8 {
		t.Fatalf("%d rows built for %d in view", built, inView)
	}
}

func TestTheEndIsFollowed(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 100)...)
	f.atEnd(t, "line 100")
	f.write("", "line 101")
	f.atEnd(t, "line 101")
}

// Many lines at once are drawn at the end in the frame that takes them.
func TestTheNewestLinesAreDrawnAtOnce(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 100)...)
	for _, text := range numbered(101, 400) {
		f.lines.Write("", []byte(text+"\n"))
	}
	f.tt.Pump()
	f.sees(t, "line 400", true)
}

// Scrolled up, the reader keeps the place while old lines go, and can jump back.
func TestThePlaceIsKeptWhileOldLinesGo(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 1000)...)
	f.scroll(t, 3)
	f.disabled(t, "Jump to latest", false)
	top := f.visible(t)[0]
	f.write("", numbered(1001, 1500)...)
	f.stays(t, top.Label, top.Rect.Y)
	f.disabled(t, "Jump to latest", false)

	f.tt.Tap("Jump to latest")
	f.atEnd(t, "line 1500")
	f.write("", "line 1501")
	f.atEnd(t, "line 1501")
}

// If the line at the top goes too, the next one that is there takes its place.
func TestTheNextLineTakesThePlaceOfOneThatGoes(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 1024)...)
	f.scroll(t, 300)
	f.scroll(t, -1)
	top := f.visible(t)[0]
	f.write("", numbered(1025, 1034)...)
	f.stays(t, "line 11", top.Rect.Y)
}

// A line above the reader's place that starts to match does not move the place.
func TestTheFilterKeepsThePlaceAsLinesStartToMatch(t *testing.T) {
	f := viewer(t)
	f.lines.Write("stderr", []byte("line with nee"))
	for _, text := range numbered(1, 100) {
		f.lines.Write("stdout", []byte("needle "+text+"\n"))
	}
	f.tt.Settle()
	f.tt.Tap("Filter logs")
	f.tt.Type("needle")
	f.scroll(t, 3)
	top := f.visible(t)[0]
	f.lines.Write("stderr", []byte("dle\n"))
	f.tt.Settle()
	f.stays(t, top.Label, top.Rect.Y)
}

// Lines that go while the wheel still turns the view do not stop the motion.
func TestTheWheelGoesOnWhileLinesGo(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 1024)...)
	f.scroll(t, 5)
	top := f.visible(t)[0]
	f.turn(t, 1)
	f.write("", numbered(1025, 1074)...)
	f.stays(t, top.Label, top.Rect.Y+100)
}

// At the end, the wheel turned further pulls past it; lines that arrive then are followed.
func TestTheWheelAtTheEndStillFollows(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 100)...)
	f.turn(t, -1)
	for _, text := range numbered(101, 110) {
		f.lines.Write("", []byte(text+"\n"))
		f.tt.Advance(16 * time.Millisecond)
	}
	f.tt.Settle()
	f.atEnd(t, "line 110")
}

// Pulled past the end by the wheel, the view is back at the end with the next lines, also
// when they arrive on every frame and no more are kept.
func TestAPullPastTheEndEndsWithNewLines(t *testing.T) {
	f := viewer(t)
	f.write("", numbered(1, 1024)...)
	last, _ := f.tt.Find("line 1024")
	f.turn(t, -1)
	for _, text := range numbered(1025, 1060) {
		f.lines.Write("", []byte(text+"\n"))
		f.tt.Advance(16 * time.Millisecond)
	}
	newest, ok := f.tt.Find("line 1060")
	if !ok || newest.Rect.Y != last.Rect.Y {
		t.Fatalf("the newest line is at %v, the last was at %v\n%s", newest, last.Rect, f.tt.Dump())
	}
}

// The view reaches the end of the longest line, also when that line was out of view while
// the reader went sideways.
func TestALongLineCanBeReachedSideways(t *testing.T) {
	f := viewer(t)
	long := "line " + strings.Repeat("w", 200)
	f.write("", long)
	f.write("", numbered(2, 100)...)
	at := f.middle(t)
	f.tt.ScrollAt(at, 1000, 0, 0) // to the far right
	f.tt.ScrollAt(at, 0, 1000, 0) // to the top
	left, _ := f.tt.Find("Filter logs")
	right, _ := f.tt.Find("Clear logs")
	row, ok := f.tt.Find(long)
	if !ok || row.Rect.X >= left.Rect.X || row.Rect.X+row.Rect.W > right.Rect.X+right.Rect.W {
		t.Fatalf("the long line is at %v\n%s", row, f.tt.Dump())
	}
}

func TestEachOpeningHasItsOwnLines(t *testing.T) {
	f := viewer(t)
	f.sees(t, "Loading…", true)
	first := f.lines
	first.Ready()
	f.tt.Settle()
	f.sees(t, "No logs", true)
	f.write("", "needle one", "other")
	f.tt.Tap("Filter logs")
	f.tt.Type("needle")

	f.tt.Tap("Close Logs")
	if f.opened != 1 || f.stopped != 1 {
		t.Fatalf("opened %d, stopped %d", f.opened, f.stopped)
	}
	f.tt.Tap("Logs")
	if f.opened != 2 || f.stopped != 1 || f.lines == first {
		t.Fatalf("opened %d, stopped %d", f.opened, f.stopped)
	}
	f.sees(t, "Loading…", true)
	if n, _ := f.tt.Find("Filter logs"); n.Value != "needle" {
		t.Fatalf("the filter is %q", n.Value)
	}
	first.Write("", []byte("needle late\n"))
	f.write("", "other", "needle two")
	f.sees(t, "needle two", true)
	f.sees(t, "needle late", false)
	f.sees(t, "needle one", false)
	f.sees(t, "other", false)
}

func TestAFailureIsToldAboveTheLines(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
	}{
		{name: "after a line", lines: []string{"before"}},
		{name: "without a line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := viewer(t)
			f.write("", tt.lines...)
			f.lines.Fail("no such file")
			f.tt.Settle()
			f.sees(t, "Could not read logs", true)
			f.sees(t, "no such file", true)
			f.sees(t, "Loading…", false)
			f.sees(t, "No logs", false)
			for _, line := range tt.lines {
				reason, _ := f.tt.Find("no such file")
				row, ok := f.tt.Find(line)
				if !ok || row.Rect.Y <= reason.Rect.Y {
					t.Fatalf("%q is not below the reason\n%s", line, f.tt.Dump())
				}
			}
		})
	}
}

func TestAPanicInTheSourceEndsItsExtension(t *testing.T) {
	for _, when := range []string{"open", "stop"} {
		t.Run(when, func(t *testing.T) {
			var log *logs.Log
			open := func(*logs.Lines) func() {
				if when == "open" {
					panic("no source")
				}
				return func() { panic("no end") }
			}
			broken := extension("Broken", func(l *workbench.Load) { log = logs.New(l, open) },
				func() gowaku.Widget { return log.View() })
			f := &feed{}
			f.tt = show(t, broken, f.extension("Logs"))
			f.tt.Tap("Broken")
			if when == "stop" {
				f.sees(t, "Broken has failed.", false)
				f.tt.Tap("Close Broken")
				f.tt.Tap("Broken")
			}
			f.sees(t, "Broken has failed.", true)
			f.tt.Tap("Logs")
			f.write("", "still here")
			f.sees(t, "still here", true)
		})
	}
}

// A source that ends by itself returns no stop.
func TestASourceNeedsNoStop(t *testing.T) {
	var log *logs.Log
	tt := show(t, extension("Once", func(l *workbench.Load) {
		log = logs.New(l, func(lines *logs.Lines) func() {
			lines.Write("", []byte("all there is\n"))
			return nil
		})
	}, func() gowaku.Widget { return log.View() }))
	s := screen{tt: tt}
	tt.Tap("Once")
	tt.Tap("Close Once")
	tt.Tap("Once")
	s.sees(t, "all there is", true)
	s.sees(t, "Once has failed.", false)
}

// Two extensions have the same viewer, each with its own lines and filter.
func TestTwoExtensionsHaveTheirOwnViewers(t *testing.T) {
	left, right := &feed{}, &feed{}
	tt := show(t, left.extension("Left logs"), right.extension("Right logs"))
	left.tt, right.tt = tt, tt
	tt.Tap("Left logs")
	left.write("", "of the left")
	tt.Tap("Filter logs")
	tt.Type("left")
	tt.Tap("Close Left logs")
	tt.Tap("Right logs")
	if n, _ := tt.Find("Filter logs"); n.Value != "" {
		t.Fatalf("the second viewer has the filter %q", n.Value)
	}
	right.write("", "of the right")
	for _, label := range []string{"Filter logs", "Jump to latest", "Copy logs", "Clear logs"} {
		right.sees(t, label, true)
	}
	right.sees(t, "of the right", true)
	right.sees(t, "of the left", false)
	if !slices.Equal([]int{left.opened, left.stopped, right.opened, right.stopped}, []int{1, 1, 1, 0}) {
		t.Fatalf("left opened %d and stopped %d, right %d and %d", left.opened, left.stopped, right.opened, right.stopped)
	}
}
