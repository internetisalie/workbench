package workbench

import (
	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
)

// Details is a link that shows and hides a technical text, such as the error behind a
// message. Without a text it is nothing.
type Details struct {
	gowaku.StatefulBase
	Text string
}

type detailsState struct {
	gowaku.StateOf[Details]
	open bool
}

func (Details) CreateState() gowaku.State { return &detailsState{} }

func (s *detailsState) Build(ctx gowaku.BuildContext) gowaku.Widget {
	content := s.Widget().Text
	if content == "" {
		return basic.SizedBox{}
	}
	link := control.Link{Label: "Details", OnPress: func() { s.SetState(func() { s.open = !s.open }) }}
	children := []gowaku.Widget{link}
	if s.open {
		link.Label = "Hide details"
		children = []gowaku.Widget{link, basic.Text{Content: content, Style: basic.ThemeOf(ctx).Text.Caption}}
	}
	return basic.Column{Size: layout.MainMin, Spacing: theme.Space4, Children: children}
}
