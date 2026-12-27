package workbench

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"

	"github.com/bankai-tensei/gowaku"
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
type Request struct {
	// Title says what is asked for. It is shown with the outcome.
	Title string
	// Record is the target. The request is refused unless the panel still shows it. Leave
	// it empty for something that is about no record in particular.
	Record string
	// Do has the effect, away from the window's goroutine. The number names this request:
	// when the user asks again after an unknown outcome, Do runs again with the same one,
	// and must not have the effect twice.
	Do func(ctx context.Context, number string) Result
	// Then, if set, hears the result on the window's goroutine, so that the view can
	// follow. It is dropped if the panel was closed in the meantime.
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

// buttonKey is the fixed target of a button. Another target makes it another button, so a
// press that began on the old one ends with it.
type buttonKey struct {
	panel         *Panel
	record, label string
}

// Button returns a button that submits r. A nil Do disables it. If the target of the
// button changes while it is pressed, the press does nothing.
func (p *Panel) Button(label string, style control.ButtonStyle, r Request) gowaku.Widget {
	b := control.Button{Label: label, Style: style, OnPress: func() { p.Submit(r) }}
	if r.Do == nil {
		b.OnPress = nil
	}
	return gowaku.Keyed(buttonKey{p, r.Record, label}, b)
}

// Submit asks for r now. It replaces the answered requests in the panel. While the same request is still waiting for its answer, another
// one is ignored.
func (p *Panel) Submit(r Request) {
	w := p.load.workbench
	if slices.ContainsFunc(w.requests[p.key()], func(q *request) bool {
		return q.Outcome == pending && q.Title == r.Title && q.Record == r.Record
	}) {
		return
	}
	kept := slices.DeleteFunc(w.requests[p.key()], func(q *request) bool {
		return q.Outcome == Accepted || q.Outcome == Refused
	})
	q := &request{Request: r, panel: p, number: rand.Text()}
	w.requests[p.key()] = append(kept, q)
	if err := p.check(r); err != nil {
		q.Result = Result{Refused, err.Error()}
		w.changed()
		return
	}
	w.run(q)
}

func (p *Panel) check(r Request) error {
	switch {
	case p.load.ended:
		return errors.New("the extension has stopped")
	case !p.shown():
		return errors.New("the panel is closed")
	case r.Record != "" && r.Record != p.record:
		return fmt.Errorf("%s is no longer shown", r.Record)
	}
	return nil
}

func (w *Workbench) run(q *request) {
	q.Result, q.opening = Result{Outcome: pending}, q.panel.opening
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

func (w *Workbench) answer(q *request, result Result) {
	q.Result = result
	if q.Outcome == Accepted && q.panel.shown() {
		w.dismiss(q)
	}
	if p := q.panel; q.Then != nil && p.shown() && p.opening == q.opening {
		p.load.call(func() { q.Then(result) })
	}
}

// canRepeat is false once the provider that q was meant for is gone.
func (q *request) canRepeat() bool { return q.Outcome == Unknown && !q.panel.load.ended }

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
