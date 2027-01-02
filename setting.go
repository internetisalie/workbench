package workbench

import (
	"fmt"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
	"github.com/bankai-tensei/gowaku/widgets/field"
)

// Setting is a value the user can change in the settings panel.
type Setting[T bool | string | float64] struct {
	workbench *Workbench
	key       settingID
}

// settingID names the value of a setting, which outlives its loading.
type settingID struct{ extension, title string }

type settingRow struct {
	title  string
	editor func() gowaku.Widget
}

// Declare registers a setting with its default. The value is kept while the application
// runs, also when the extension is unloaded.
func Declare[T bool | string | float64](l *Load, title string, value T) *Setting[T] {
	for _, row := range l.settings {
		if row.title == title {
			l.invalid = fmt.Errorf("two settings are called %q", title)
		}
	}
	s := &Setting[T]{workbench: l.workbench, key: settingID{extension: l.name, title: title}}
	if _, ok := s.workbench.values[s.key].(T); !ok {
		s.workbench.values[s.key] = value
	}
	l.settings = append(l.settings, settingRow{title: title, editor: func() gowaku.Widget {
		switch value := s.workbench.values[s.key].(type) {
		case bool:
			return basic.Row{Cross: layout.CrossCenter, Spacing: theme.Space8, Children: []gowaku.Widget{
				control.Switch{Label: title, Value: value, OnChange: func(v bool) { s.set(v) }},
				basic.Expanded{Child: basic.Text{Content: title}},
			}}
		case float64:
			return field.NumberField{Label: title, Value: value, OnChange: func(v float64) { s.set(v) }}
		default:
			return field.Input{Label: title, Value: fmt.Sprint(value), OnChange: func(v string) { s.set(v) }}
		}
	}})
	return s
}

// Value returns the current value, for the window's goroutine.
func (s *Setting[T]) Value() T {
	value, _ := s.workbench.values[s.key].(T)
	return value
}

func (s *Setting[T]) set(value any) {
	s.workbench.values[s.key] = value
	s.workbench.changed()
}

// settingsExtension shows every setting. It uses the same extension points as the others.
func settingsExtension(w *Workbench) Extension {
	return Extension{Name: "Workbench", Start: func(l *Load) error {
		p := l.Panel(PanelOptions{ID: "settings", Title: "Settings", Icon: icons.Settings(), Side: Right,
			Build: func(string) gowaku.Widget { return settingsView{workbench: w} }})
		l.Command(Command{Name: "Show settings", Run: func() { p.Open("") }})
		return nil
	}}
}

type settingsView struct {
	gowaku.StatelessBase
	workbench *Workbench
}

func (v settingsView) Build(ctx gowaku.BuildContext) gowaku.Widget {
	var rows []gowaku.Widget
	for _, l := range v.workbench.loads {
		if len(l.settings) == 0 {
			continue
		}
		group := []gowaku.Widget{basic.Text{Content: l.name, Style: basic.ThemeOf(ctx).Text.Section}}
		for _, s := range l.settings {
			group = append(group, gowaku.Keyed(s.title, s.editor()))
		}
		rows = append(rows, gowaku.Keyed(l, column(group...)))
	}
	if len(rows) == 0 {
		return basic.Text{Content: "No extension has settings."}
	}
	return column(rows...)
}

// column stacks children across the whole width.
func column(children ...gowaku.Widget) gowaku.Widget {
	return basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space12, Children: children}
}
