package workbench

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
)

// Outcome is how a request ended.
type Outcome string

const (
	Accepted = Outcome("accepted")
	// Refused means that this attempt has done nothing.
	Refused = Outcome("refused")
	// Unknown means that it may or may not have happened. Only the user asks again.
	Unknown = Outcome("unknown")
	// Waiting is not an answer: the request has none yet. Only Request.State hears it.
	Waiting = Outcome("waiting for an answer")
)

// Result is the answer to a request. Reason explains any outcome but Accepted. The panel
// shows it with a refused request, and behind a details link with an unknown one.
type Result struct {
	Outcome Outcome
	Reason  string
}

// Request asks the workbench for an effect outside the window. An extension describes it;
// the workbench does it, once. An acceptance leaves at once if the opening of the panel
// that asked is still shown. Every other outcome, and an acceptance that it did not show,
// stays in the panel until the user dismisses it.
//
// Asking again repeats the request as it was. If a newer one for the same target was accepted
// since, the older one can write over it.
type Request struct {
	// Title says what is asked for, in full. It is shown with the outcome, and is only
	// text for people: two requests may have the same one.
	Title string
	// Record is the panel's own record that the request belongs to. The request is refused
	// unless the panel still shows it. Leave it empty if any record may be shown.
	Record string
	// Target is the full ID of what the request acts on, such as one row of a list. If it
	// is empty, that is Record, and without a Record the panel as a whole. While a request
	// for a target waits for its answer, the panel takes no other one for it.
	Target string
	// Revision, if set, changes whenever the input behind a button changes, changing back
	// included. A press of a button that was drawn for another revision does nothing.
	Revision func() uint64
	// Do has the effect, away from the window's goroutine. The number names this request:
	// when the user asks again after an unknown outcome, Do runs again with the same one,
	// and must not have the effect twice. Do must return, if need be with an unknown
	// outcome after a time of its own: until then, Target stays blocked in this loading.
	Do func(ctx context.Context, number string) Result
	// State, if set, hears every change of the request on the window's goroutine, whether
	// the panel is open or not: Waiting on admission and on each repeat, each answer, and
	// an empty Result once a refused or unknown row is dismissed. It runs before Then, and
	// is dropped once the loading has ended.
	State func(Result)
	// Then, if set, hears the result on the window's goroutine, so that the view can
	// follow. It is dropped if the panel was closed in the meantime, or no longer shows
	// Record.
	Then func(Result)
}

// request is a Request on its way or answered.
type request struct {
	Request
	Result
	panel   *Panel
	opening int
	number  string
	repeats int
}

func (r Request) target() string { return cmp.Or(r.Target, r.Record) }

// buttonKey is what a button stands for. Another record, target or revision makes it
// another button, so a press that began on the old one ends with it.
type buttonKey struct {
	panel                 *Panel
	record, target, label string
	revision              uint64
}

// Button returns a button that submits r. It is disabled if Do is nil. While a request for
// the same target waits for its answer, it does nothing, but keeps the keyboard. If the
// record, the target or the revision of the button changes while it is pressed, the press
// does nothing.
func (p *Panel) Button(label string, style control.ButtonStyle, r Request) gowaku.Widget {
	var drawn uint64
	if r.Revision != nil {
		drawn = r.Revision()
	}
	// Space and Enter press a button that may not be drawn again since the input changed.
	press := func() {
		now := drawn
		if r.Revision != nil {
			p.load.call(func() { now = r.Revision() })
		}
		if now == drawn {
			p.Submit(r)
		}
	}
	b := control.Button{Label: label, Style: style, OnPress: press}
	opacity := float32(1)
	switch {
	case r.Do == nil:
		b.OnPress = nil
	case p.waiting(r.target()):
		b.OnPress, b.State, opacity = func() {}, semantics.Disabled, 0.5
	}
	key := buttonKey{panel: p, record: r.Record, target: r.target(), label: label, revision: drawn}
	return gowaku.Keyed(key, basic.Opacity{Opacity: opacity, Child: b})
}

// Submit asks for r now. If r cannot be asked for, because its record is no longer shown or
// a request for the same target still waits, the panel shows it as refused.
func (p *Panel) Submit(r Request) {
	w := p.load.workbench
	err := p.check(r)
	q := &request{Request: r, panel: p, opening: p.opening}
	w.requests[p.key()] = append(w.requests[p.key()], q)
	if err != nil {
		q.Result = Result{Outcome: Refused, Reason: err.Error()}
		q.tell(q.Result)
		w.changed()
		return
	}
	q.number = rand.Text()
	w.run(q)
}

// SubmitAlways asks for r as Submit does, also while the panel is closed or shows another
// record, and while the window closes. It reports whether r went out: if the loading has
// stopped, Do is nil or the target waits, nothing happens and no row stands in the panel.
func (p *Panel) SubmitAlways(r Request) bool {
	if p.load.stopped() || r.Do == nil || p.waiting(r.target()) {
		return false
	}
	w := p.load.workbench
	q := &request{Request: r, panel: p, opening: p.opening, number: rand.Text()}
	w.requests[p.key()] = append(w.requests[p.key()], q)
	w.run(q)
	return true
}

// waiting reports whether a request for target has no answer yet. One of an earlier loading
// does not count: it may never get one.
func (p *Panel) waiting(target string) bool {
	return slices.ContainsFunc(p.load.workbench.requests[p.key()], func(q *request) bool {
		return q.panel == p && q.Outcome == Waiting && q.target() == target
	})
}

func (p *Panel) check(r Request) error {
	switch {
	case p.load.stopped():
		return errors.New("the extension has stopped")
	case p.load.workbench.closing:
		return errors.New("the window is closing")
	case !p.shown():
		return errors.New("the panel is closed")
	case r.Record != "" && r.Record != p.record:
		return fmt.Errorf("%s is no longer shown", r.Record)
	case p.waiting(r.target()):
		return errors.New("an earlier request for the same is still waiting for its answer")
	}
	return nil
}

// run sends q, the first time or again.
func (w *Workbench) run(q *request) {
	q.Result = Result{Outcome: Waiting}
	repeated := q.repeats > 0
	q.repeats++
	w.start(func() {
		result := attempt(w.ctx, q, repeated)
		w.post(func() { w.answer(q, result) })
	})
	q.tell(q.Result)
	w.changed()
}

// attempt has the effect, away from the window's goroutine.
func attempt(ctx context.Context, q *request, repeated bool) Result {
	var result Result
	err := contain(func() error {
		result = q.Do(ctx, q.number)
		return nil
	})
	switch {
	case err != nil:
		return Result{Outcome: Unknown, Reason: err.Error()}
	case result.Outcome != Accepted && result.Outcome != Refused:
		result.Outcome = Unknown
	case repeated && result.Outcome == Refused:
		// That speaks of this attempt only, not of the first.
		result.Outcome = Unknown
	}
	return result
}

// repeat asks again. A press that comes too late, such as a second one, does nothing.
func (w *Workbench) repeat(q *request) {
	if q.canRepeat() {
		w.run(q)
	}
}

// answer settles q. An acceptance leaves at once if the opening that asked shows it.
func (w *Workbench) answer(q *request, result Result) {
	q.Result = result
	p := q.panel
	asked := p.shown() && p.opening == q.opening
	if result.Outcome == Accepted && asked {
		w.remove(q)
	}
	q.tell(result)
	if q.Then != nil && asked && (q.Record == "" || q.Record == p.record) {
		p.load.call(func() { q.Then(result) })
	}
}

// tell lets State hear how the request stands, if its loading still runs.
func (q *request) tell(result Result) {
	if q.State != nil {
		q.panel.load.call(func() { q.State(result) })
	}
}

// canRepeat is false once the provider that q was meant for is gone, while the window
// closes, and while another request for the same target waits.
func (q *request) canRepeat() bool {
	p := q.panel
	return q.Outcome == Unknown && !p.load.stopped() && !p.load.workbench.closing && !p.waiting(q.target())
}

// remove takes the row of q away, and reports whether it was there.
func (h *history) remove(q *request) bool {
	key := q.panel.key()
	rows := len(h.requests[key])
	h.requests[key] = slices.DeleteFunc(h.requests[key], func(other *request) bool { return other == q })
	return len(h.requests[key]) < rows
}

// dismiss takes an answered row away. A press that comes too late, such as one after Ask
// again, does nothing.
func (w *Workbench) dismiss(q *request) {
	if q.Outcome == Waiting || !w.remove(q) {
		return
	}
	if q.Outcome != Accepted {
		q.tell(Result{})
	}
	w.changed()
}
