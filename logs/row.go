package logs

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/text"
	"github.com/bankai-tensei/gowaku/widgets/basic"
)

const (
	metaSize    = 11
	matchWeight = 600
	columnGap   = 2 // characters between columns
)

// face is how the rows of one build are drawn.
type face struct {
	code, meta, warning text.Style
	match               *regexp.Regexp
	columns             columns // without the time if it is hidden
	advance             advance
}

// advance is the width of a character of the monospace font in each size.
type advance struct{ code, meta float32 }

func faceOf(ctx core.BuildContext, v *viewState) face {
	th := basic.ThemeOf(ctx)
	kept := &v.opening.lines.kept
	f := face{code: th.Text.Code.WithMaxLines(1), meta: th.Text.Code.WithSize(metaSize).WithColor(th.Color.Ink2),
		match: kept.filter, columns: kept.columns}
	f.warning = f.meta.WithColor(th.Color.Warning)
	f.columns.time = f.columns.time && !v.hideTime
	shaper, _ := core.DependOn[*text.Shaper](ctx)
	measure := func(style text.Style) float32 { return shaper.Shape("0", style).Layout(geom.Inf).Size().W }
	f.advance = advance{code: measure(f.code), meta: measure(f.meta)}
	return f
}

// column is lines[first:last] at their places among all of lines.
func (f face) column(lines []*line, first, last int) core.Widget {
	children := make([]core.Widget, 0, last-first+2)
	children = append(children, basic.SizedBox{Height: float32(first * rowHeight)})
	for _, ln := range lines[first:last] {
		children = append(children, gowaku.Keyed(ln.number,
			basic.SizedBox{Height: rowHeight, Child: basic.RichText{Spans: f.spans(ln), Style: f.code}}))
	}
	children = append(children, basic.SizedBox{Height: float32((len(lines) - last) * rowHeight)})
	return basic.Column{Cross: layout.CrossStart, Size: layout.MainMin, Children: children}
}

// spans is a row as one text, so that a copy of a selection keeps it on one line. The
// columns line up because the font is monospace.
func (f face) spans(ln *line) []text.Span {
	var spans []text.Span
	if f.columns.time {
		spans = append(spans, text.Span{Text: padded(ln.stamp, stampCells), Style: f.meta})
	}
	if f.columns.stream > 0 {
		style := f.meta
		if ln.stream == "stderr" {
			style = f.warning
		}
		spans = append(spans, text.Span{Text: padded(ln.stream, f.columns.stream), Style: style})
	}
	return append(spans, marked(ln.shown(), f.match)...)
}

// width is how wide the widest row of lines is, or more.
func (f face) width(lines []*line) float32 {
	prefix := 0
	if f.columns.time {
		prefix += stampCells + columnGap
	}
	if f.columns.stream > 0 {
		prefix += f.columns.stream + columnGap
	}
	widest := 0
	for _, ln := range lines {
		widest = max(widest, ln.cells)
	}
	return float32(prefix)*f.advance.meta + float32(widest+1)*f.advance.code
}

// padded is a column of width characters, and the gap after it.
func padded(s string, width int) string {
	return s + strings.Repeat(" ", width-utf8.RuneCountInString(s)+columnGap)
}

// marked is shown with what match finds set bold.
func marked(shown string, match *regexp.Regexp) []text.Span {
	if match == nil {
		return []text.Span{{Text: shown}}
	}
	var spans []text.Span
	from := 0
	for _, at := range match.FindAllStringIndex(shown, -1) {
		spans = append(spans, text.Span{Text: shown[from:at[0]]},
			text.Span{Text: shown[at[0]:at[1]], Style: text.Style{Weight: matchWeight}})
		from = at[1]
	}
	return append(spans, text.Span{Text: shown[from:]})
}
