package workbench

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/markdown"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
	"github.com/bankai-tensei/gowaku/widgets/field"
)

// Link recognises references in the prose of every extension.
type Link struct {
	Pattern *regexp.Regexp
	// Targets says where a match can lead. Without any it stays plain text. The owner is
	// the extension that the text belongs to, or empty; only targets of that one count
	// then. Targets runs while the window is drawn, so it must be quick and change nothing.
	Targets func(match, owner string) []Target
}

// Target is a record in a panel of an extension. The workbench ties it to the present
// loading of that extension.
type Target struct {
	Extension, Panel, Record string
	// Label names the target where the user has to choose between several.
	Label string
}

// Link registers a link.
func (l *Load) Link(link Link) { l.links = append(l.links, link) }

// Prose shows a text in Markdown, which can be selected and copied, with the links that
// all extensions recognise in it. Code and links of its author are left alone. The owner
// is the extension that the text belongs to, or empty if it belongs to none.
func (l *Load) Prose(owner, text string) gowaku.Widget {
	return prose{workbench: l.workbench, owner: owner, text: text}
}

// place is a Target that cannot come to mean another one.
type place struct {
	panel         *Panel
	record, label string
}

// reference is a match in a text and where it leads.
type reference struct {
	start, end int
	text       string
	from       *Load
	places     []place
}

// open goes to a place, unless the reference or the place is gone.
func (r reference) open(p place) {
	if !r.from.ended && !p.panel.load.ended {
		p.panel.Open(p.record)
	}
}

// maxLinked is how much of a text is searched for links, in bytes.
const maxLinked = 64 << 10

var blankLine = regexp.MustCompile(`\n[ \t\r]*\n`)

// searched returns the part of a text that is searched for links. It ends with a paragraph,
// since half a reference could be another one.
func searched(text string) string {
	if len(text) <= maxLinked {
		return text
	}
	blank := blankLine.FindAllStringIndex(text[:maxLinked], -1)
	if len(blank) == 0 {
		return ""
	}
	return text[:blank[len(blank)-1][0]]
}

// references finds the links in a text. Where matches overlap, the first one wins, then the
// longest, then the one whose extension has the first name in the alphabet.
func (w *Workbench) references(owner, text string) []reference {
	loads := slices.SortedFunc(slices.Values(w.loads), func(a, b *Load) int { return cmp.Compare(a.name, b.name) })
	var found []reference
	text = searched(text)
	runs, addresses := proseIn(text), addressesIn(text)
	for _, l := range loads {
		for _, link := range l.links {
			known := map[string][]place{}
			for _, run := range runs {
				for _, at := range link.Pattern.FindAllStringIndex(text[run.start:run.end], -1) {
					r := reference{start: run.start + at[0], end: run.start + at[1], from: l}
					r.text = text[r.start:r.end]
					if !canLink(text, r.start, r.end) || addresses.contain(r.start) {
						continue
					}
					places, ok := known[r.text]
					if !ok {
						places = w.places(l, link, r.text, owner)
						known[r.text] = places
					}
					if r.places = places; len(places) > 0 {
						found = append(found, r)
					}
				}
			}
		}
	}
	slices.SortStableFunc(found, func(a, b reference) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	end := 0
	return slices.DeleteFunc(found, func(r reference) bool {
		if r.start < end {
			return true
		}
		end = r.end
		return false
	})
}

func (w *Workbench) places(l *Load, link Link, match, owner string) []place {
	if l.failing {
		return nil
	}
	var targets []Target
	err := contain(func() error { targets = link.Targets(match, owner); return nil })
	if err != nil {
		l.failing = true               // so it is not asked again until then
		w.post(func() { l.fail(err) }) // not while drawing
		return nil
	}
	var places []place
	for _, t := range targets {
		to := w.find(t.Extension)
		if to == nil || to.ended || owner != "" && owner != t.Extension {
			continue
		}
		if i := slices.IndexFunc(to.panels, func(p *Panel) bool { return p.options.ID == t.Panel }); i >= 0 {
			places = append(places, place{to.panels[i], t.Record, cmp.Or(t.Label, t.Extension)})
		}
	}
	return places
}

type prose struct {
	gowaku.StatelessBase
	workbench   *Workbench
	owner, text string
}

func (p prose) Build(gowaku.BuildContext) gowaku.Widget {
	linked := linkedProse{references: map[string]reference{}}
	var source, key strings.Builder
	end := 0
	for i, r := range p.workbench.references(p.owner, p.text) {
		// An author who writes an address like this cannot know the random part.
		address := fmt.Sprintf("link:%s-%d", p.workbench.secret, i)
		linked.references[address] = r
		fmt.Fprintf(&key, "%d", r.from.number)
		for _, to := range r.places {
			fmt.Fprintf(&key, " %d %q %q %q", to.panel.load.number, to.panel.options.ID, to.record, to.label)
		}
		key.WriteByte('\n')
		fmt.Fprintf(&source, "%s[%s](%s)", p.text[end:r.start], r.text, address)
		end = r.end
	}
	source.WriteString(p.text[end:])
	linked.source = source.String()
	// The toolkit's links act on what they mean when they are released. With another
	// target this is another widget, so a press that began on the old one ends with it.
	return gowaku.Keyed(key.String()+linked.source, linked)
}

// linkedProse is a text whose links have been worked out.
type linkedProse struct {
	gowaku.StatefulBase
	source     string
	references map[string]reference // by address
}

type linkedProseState struct {
	gowaku.StateOf[linkedProse]
	choosing string // the address whose places are shown, or empty
}

func (linkedProse) CreateState() gowaku.State { return &linkedProseState{} }

func (s *linkedProseState) follow(address string) {
	r, ok := s.Widget().references[address]
	switch {
	case !ok: // a link of the author
	case len(r.places) == 1:
		r.open(r.places[0])
	case s.choosing == address:
		s.SetState(func() { s.choosing = "" })
	default:
		s.SetState(func() { s.choosing = address })
	}
}

func (s *linkedProseState) Build(gowaku.BuildContext) gowaku.Widget {
	shown := field.SelectionArea{Child: markdown.Markdown{Source: s.Widget().source, OnLinkTap: s.follow}}
	r, ok := s.Widget().references[s.choosing]
	if !ok {
		return shown
	}
	choices := []gowaku.Widget{basic.Text{Content: r.text + " is in:"}}
	for _, to := range r.places {
		choices = append(choices, control.Link{Label: to.label, OnPress: func() {
			s.SetState(func() { s.choosing = "" })
			r.open(to)
		}})
	}
	return basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space4,
		Children: []gowaku.Widget{shown, basic.Wrap{Spacing: theme.Space12, Children: choices}}}
}
