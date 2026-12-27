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

	pending = Outcome("waiting for an answer")
)

// Result is the answer to a request. Reason explains any outcome but Accepted. The panel
// shows it with a refused request, and behind a details link with an unknown one.
type Result struct {
	Outcome Outcome
	Reason  string
}

// Request asks the workbench for an effect outside the window. An extension describes it;
// the workbench does it, once. A refused or unknown outcome stays in the panel until the user
// dismisses it. An accepted one is shown only if the panel was closed when it came, the next
// time the panel is open.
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
	// Do has the effect, away from the window's goroutine. The number names this request:
	// when the user asks again after an unknown outcome, Do runs again with the same one,
	// and must not have the effect twice. Do must return, if need be with an unknown
	// outcome after a time of its own: until then, Target stays blocked in this loading.
	Do func(ctx context.Context, number string) Result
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

// buttonKey is what a button stands for. Another record or target makes it another button,
// so a press that began on the old one ends with it.
type buttonKey struct {
	panel                 *Panel
	record, target, label string
}

// Button returns a button that submits r. It is disabled if Do is nil. While a request for
// the same target waits for its answer, it does nothing, but keeps the keyboard. If the record or the target of the button
// changes while it is pressed, the press does nothing.
func (p *Panel) Button(label string, style control.ButtonStyle, r Request) gowaku.Widget {
	b := control.Button{Label: label, Style: style, OnPress: func() { p.Submit(r) }}
	opacity := float32(1)
	switch {
	case r.Do == nil:
		b.OnPress = nil
	case p.waiting(r.target()):
		b.OnPress, b.State, opacity = func() {}, semantics.Disabled, 0.5
	}
	return gowaku.Keyed(buttonKey{p, r.Record, r.target(), label}, basic.Opacity{Opacity: opacity, Child: b})
}

// Submit asks for r now. If r cannot be asked for, because its record is no longer shown or
// a request for the same target still waits, the panel shows it as refused.
func (p *Panel) Submit(r Request) {
	w := p.load.workbench
	err := p.check(r)
	p.forget()
	q := &request{Request: r, panel: p, opening: p.opening, number: rand.Text()}
	w.requests[p.key()] = append(w.requests[p.key()], q)
	if err != nil {
		q.Result = Result{Refused, err.Error()}
		w.changed()
		return
	}
	w.run(q)
}

// waiting reports whether a request for target has no answer yet. One of an earlier loading
// does not count: it may never get one.
func (p *Panel) waiting(target string) bool {
	return slices.ContainsFunc(p.load.workbench.requests[p.key()], func(q *request) bool {
		return q.panel == p && q.Outcome == pending && q.target() == target
	})
}

func (p *Panel) check(r Request) error {
	switch {
	case p.load.ended:
		return errors.New("the extension has stopped")
	case !p.shown():
		return errors.New("the panel is closed")
	case r.Record != "" && r.Record != p.record:
		return fmt.Errorf("%s is no longer shown", r.Record)
	case p.waiting(r.target()):
		return errors.New("an earlier request for the same is still waiting for its answer")
	}
	return nil
}

func (w *Workbench) run(q *request) {
	q.Result = Result{Outcome: pending}
	repeated := q.repeats > 0
	q.repeats++
	go func() {
		var result Result
		err := contain(func() error {
			result = q.Do(w.ctx, q.number)
			return nil
		})
		switch {
		case err != nil:
			result = Result{Unknown, err.Error()}
		case result.Outcome != Accepted && result.Outcome != Refused:
			result.Outcome = Unknown
		case repeated && result.Outcome == Refused:
			// That speaks of this attempt only, not of the first.
			result.Outcome = Unknown
		}
		w.post(func() { w.answer(q, result) })
	}()
	w.changed()
}

// repeat asks again. A press that comes too late, such as a second one, does nothing.
func (w *Workbench) repeat(q *request) {
	if q.canRepeat() {
		w.run(q)
	}
}

func (w *Workbench) answer(q *request, result Result) {
	q.Result = result
	if q.Outcome == Accepted && q.panel.shown() {
		w.dismiss(q)
	}
	p := q.panel
	if q.Then != nil && p.shown() && p.opening == q.opening && (q.Record == "" || q.Record == p.record) {
		p.load.call(func() { q.Then(result) })
	}
}

// canRepeat is false once the provider that q was meant for is gone, and while another
// request for the same target waits.
func (q *request) canRepeat() bool {
	return q.Outcome == Unknown && !q.panel.load.ended && !q.panel.waiting(q.target())
}

// forget drops the requests of the panel that were accepted.
func (p *Panel) forget() {
	requests := p.load.workbench.requests
	requests[p.key()] = slices.DeleteFunc(requests[p.key()], func(q *request) bool { return q.Outcome == Accepted })
}

func (w *Workbench) dismiss(q *request) {
	key := q.panel.key()
	w.requests[key] = slices.DeleteFunc(w.requests[key], func(other *request) bool { return other == q })
	w.changed()
}
