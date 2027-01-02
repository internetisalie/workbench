package logs

import (
	"strings"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
	"github.com/bankai-tensei/gowaku/widgets/field"
	"github.com/bankai-tensei/gowaku/widgets/overlay"
)

const (
	clockPath = "M12 2 A10 10 0 1 0 12 22 A10 10 0 1 0 12 2 Z M12 4 A8 8 0 1 1 12 20 A8 8 0 1 1 12 4 Z " +
		"M11 7 H13 V11.6 L16 14.4 L14.6 15.8 L11 12.4 Z"
	followPath = "M11.2 5 L12.8 5 L12.8 15.8 L17.6 11 L18.73 12.13 L12 18.86 L5.27 12.13 L6.4 11 L11.2 15.8 Z"
)

// glyph parses the path of an icon of this package.
func glyph(d string) *paint.Path {
	path, err := paint.ParseSVGPath(d)
	if err != nil {
		panic(err)
	}
	return path
}

// toolbar is what is above the rows. shown counts the lines the filter lets through.
type toolbar struct {
	gowaku.StatelessBase
	view  *viewState
	shown int
}

func (t toolbar) Build(ctx gowaku.BuildContext) gowaku.Widget {
	s := t.view
	tools := []gowaku.Widget{basic.Expanded{Child: field.Input{Label: "Filter logs", HideLabel: true,
		Placeholder: "Filter logs…", Value: s.Widget().log.query, OnChange: s.search}}}
	if s.opening.lines.kept.columns.time {
		tools = append(tools, gowaku.Keyed("times", t.times()))
	}
	tools = append(tools, gowaku.Keyed("latest", t.latest()), gowaku.Keyed("copy", t.copyAll(ctx)),
		gowaku.Keyed("clear", tool(control.Button{Label: "Clear logs", Icon: icons.Trash(),
			OnPress: func() { s.SetState(s.opening.lines.kept.clear) }})))
	return basic.Row{Cross: layout.CrossCenter, Spacing: theme.Space4, Children: tools}
}

func (t toolbar) times() gowaku.Widget {
	s := t.view
	label := "Hide timestamps"
	if s.hideTime {
		label = "Show timestamps"
	}
	return tool(control.Button{Label: label, Icon: s.Widget().log.clock,
		OnPress: func() { s.SetState(func() { s.hideTime = !s.hideTime }) }})
}

func (t toolbar) latest() gowaku.Widget {
	s := t.view
	button := control.Button{Label: "Jump to latest", Icon: s.Widget().log.follow}
	if s.away && t.shown > 0 {
		button.OnPress = func() { s.rows.Jump(s.rows.Position().MaxOffset) }
	}
	return tool(button)
}

// copyAll takes every line the filter lets through, in view or not.
func (t toolbar) copyAll(ctx gowaku.BuildContext) gowaku.Widget {
	button := control.Button{Label: "Copy logs", Icon: icons.Copy()}
	if t.shown > 0 {
		button.OnPress = func() {
			matching := t.view.opening.lines.kept.matching()
			texts := make([]string, len(matching))
			for i, ln := range matching {
				texts[i] = ln.copied()
			}
			ctx.Host().SetClipboardText(strings.Join(texts, "\n"))
		}
	}
	return tool(button)
}

// tool is a small button of the toolbar, whose label is its tooltip.
func tool(button control.Button) gowaku.Widget {
	button.HideLabel, button.Style, button.Size = true, control.ButtonQuiet, control.ButtonSmall
	return overlay.Tooltip{Message: button.Label, Child: button}
}
