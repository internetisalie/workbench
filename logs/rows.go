package logs

import (
	"slices"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/field"
)

const (
	rowHeight = 20
	// overscan is how many rows are built on each side of those in view.
	overscan = 3
)

// rows draws the lines in view. lines is not empty.
type rows struct {
	gowaku.StatefulBase
	lines []*line
	view  *viewState
}

// rowsState keeps the vertical place. It is the scroll of its view itself, so that it can
// move the place, and a wheel motion under way, when the content changes.
type rowsState struct {
	basic.ScrollState
	first, last int // the rows built
}

func (rows) CreateState() gowaku.State { return &rowsState{} }

func (s *rowsState) InitState() {
	s.ScrollState.InitState()
	s.StickToEnd = true
	v := s.Widget().(rows).view
	v.rows = s
	s.OnScroll = func(p basic.ScrollPosition) {
		if away := !p.AtEnd(); away != v.away {
			v.SetState(func() { v.away = away })
		}
		first, last := built(len(s.Widget().(rows).lines), s.Metrics.View, p.Offset)
		if first != s.first || last != s.last {
			s.SetState(func() {})
		}
	}
}

// DidUpdateWidget follows the end if the view is there. Elsewhere the line at the top stays
// where it is.
func (s *rowsState) DidUpdateWidget(old core.Widget) {
	lines := s.Widget().(rows).lines
	offset, at := s.Offset.Value(), s.Position()
	limit := max(float64(len(lines)*rowHeight)-s.Metrics.View, 0)
	var to float64
	switch {
	case !at.AtEnd():
		to = keptPlace(old.(rows).lines, lines, offset)
	case offset > at.MaxOffset:
		// New content ends a pull past the end: a return that is moved on every frame
		// starts over each time, and never gets there.
		s.Scroller.Jump(limit)
		return
	default:
		to = offset + limit - at.MaxOffset
	}
	s.Offset.Set(to)
	s.Scroller.Shift(to - offset)
}

// keptPlace is the offset that shows the line at the top of before, or else the next one
// still there, where it was.
func keptPlace(before, after []*line, offset float64) float64 {
	top := min(max(int(offset/rowHeight), 0), len(before)-1)
	i, found := slices.BinarySearchFunc(after, before[top].number,
		func(ln *line, number int) int { return ln.number - number })
	place := float64(i * rowHeight)
	if found {
		place += offset - float64(top*rowHeight)
	}
	return place
}

// built is the rows to build of n: those in a view of height at offset, and overscan more
// on each side.
func built(n int, height, offset float64) (first, last int) {
	inView := int(height/rowHeight) + 2 // one partly shown at each end
	top := min(max(int(offset/rowHeight), 0), max(n-inView, 0))
	return max(top-overscan, 0), min(top+inView+overscan, n)
}

func (s *rowsState) Build(core.BuildContext) core.Widget {
	return basic.LayoutBuilder{Content: s.table}
}

// table scrolls the rows up and down inside a view that scrolls sideways, so that both
// scroll bars are at the edges of what is seen.
func (s *rowsState) table(ctx core.BuildContext, c layout.Constraints) core.Widget {
	w := s.Widget().(rows)
	s.first, s.last = built(len(w.lines), float64(c.MaxH), s.Offset.Value())
	f := faceOf(ctx, w.view)
	content := basic.SizedBox{Width: max(c.MaxW, f.width(w.lines)), Height: c.MaxH,
		Child: basic.Viewport{State: &s.ScrollState, Child: f.column(w.lines, s.first, s.last)}}
	return field.SelectionArea{Child: basic.ScrollFrame{Axis: layout.Vertical, State: &s.ScrollState,
		View: basic.Scroll{Horizontal: true, Child: content}}}
}
