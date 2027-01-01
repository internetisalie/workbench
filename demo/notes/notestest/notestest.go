// Package notestest has what the tests of the notes share: the behavior every supplier has
// to show, and a connection that can be cut.
package notestest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
)

const (
	long      = 20 * time.Second
	emptyWait = 10 * time.Millisecond
)

type behaviorCtx struct {
	t       *testing.T
	service notes.Notes
}

// Behavior checks the contract (proof 7). It knows nothing but the contract, so it is the
// same for every supplier. The service may hold notes already.
func Behavior(t *testing.T, service notes.Notes) {
	t.Run("add and change", func(t *testing.T) { behaviorAddAndChange(behaviorCtx{t: t, service: service}) })
	t.Run("a number counts once", func(t *testing.T) { behaviorIdempotentNumber(behaviorCtx{t: t, service: service}) })
	t.Run("refusals", func(t *testing.T) { behaviorRefusals(behaviorCtx{t: t, service: service}) })
	t.Run("changes", func(t *testing.T) { behaviorChanges(behaviorCtx{t: t, service: service}) })
	t.Run("a position it cannot continue from", func(t *testing.T) { behaviorTooOld(behaviorCtx{t: t, service: service}) })
}

func behaviorWrite(b behaviorCtx, r notes.Request, want notes.Outcome) notes.Result {
	b.t.Helper()
	result := b.service.Write(b.t.Context(), r)
	if result.Outcome != want {
		b.t.Fatalf("%+v: %+v, want %s", r, result, want)
	}
	if (result.Reason == "") != (want == notes.Accepted) {
		b.t.Fatalf("%+v: reason %q", r, result.Reason)
	}
	return result
}

func behaviorList(b behaviorCtx) notes.List {
	b.t.Helper()
	list, err := b.service.List(b.t.Context())
	if err != nil {
		b.t.Fatal(err)
	}
	return list
}

func behaviorAddAndChange(b behaviorCtx) {
	before := behaviorList(b)
	note := behaviorWrite(b, notes.Request{Number: rand.Text(), Text: "one"}, notes.Accepted).Note
	if l := behaviorList(b); l.At != before.At+1 || !slices.Contains(l.Notes, notes.Note{ID: note.ID, Text: "one"}) {
		b.t.Fatalf("%+v after %+v", l, before)
	}
	behaviorWrite(b, notes.Request{Number: rand.Text(), ID: note.ID, Text: "two"}, notes.Accepted)
	if l := behaviorList(b); len(l.Notes) != len(before.Notes)+1 || !slices.Contains(l.Notes, notes.Note{ID: note.ID, Text: "two"}) {
		b.t.Fatalf("%+v after %+v", l, before)
	}
}

func behaviorIdempotentNumber(b behaviorCtx) {
	request := notes.Request{Number: rand.Text(), Text: "once"}
	first, at := behaviorWrite(b, request, notes.Accepted), behaviorList(b).At
	if again := behaviorWrite(b, request, notes.Accepted); again != first {
		b.t.Fatalf("%+v, then %+v", first, again)
	}
	request.Text = "other"
	behaviorWrite(b, request, notes.Refused)
	if now := behaviorList(b).At; now != at {
		b.t.Fatalf("position %d, then %d", at, now)
	}
}

func behaviorRefusals(b behaviorCtx) {
	at := behaviorList(b).At
	behaviorWrite(b, notes.Request{Text: "no number"}, notes.Refused)
	behaviorWrite(b, notes.Request{Number: rand.Text()}, notes.Refused)
	behaviorWrite(b, notes.Request{Number: rand.Text(), ID: "NOTE-0", Text: "no such note"}, notes.Refused)
	behaviorWrite(b, notes.Request{Number: rand.Text(), Text: strings.Repeat("x", 2<<20)}, notes.Refused)
	behaviorWrite(b, notes.Request{Number: rand.Text(), Text: "\xff"}, notes.Refused)
	behaviorWrite(b, notes.Request{Number: strings.Repeat("1", 2<<20), Text: "long number"}, notes.Refused)
	if now := behaviorList(b).At; now != at {
		b.t.Fatalf("position %d, then %d", at, now)
	}
	// What takes the most room on the way.
	behaviorWrite(b, notes.Request{Number: rand.Text(), Text: strings.Repeat("\x01", notes.MaxText)}, notes.Accepted)
}

func behaviorChanges(b behaviorCtx) {
	start := behaviorList(b)
	first := behaviorWrite(b, notes.Request{Number: rand.Text(), Text: "news"}, notes.Accepted).Note
	changes, err := b.service.Changes(b.t.Context(), start.At, long)
	if err != nil || !slices.Equal(changes, []notes.Change{{At: start.At + 1, Note: first}}) {
		b.t.Fatalf("after first write: %+v, %v; want %+v", changes, err, []notes.Change{{At: start.At + 1, Note: first}})
	}
	assertSecondChangeAndEmptyWaits(b, start, first)
}

func assertSecondChangeAndEmptyWaits(b behaviorCtx, start notes.List, first notes.Note) {
	b.t.Helper()
	second := behaviorWrite(b, notes.Request{Number: rand.Text(), ID: first.ID, Text: "more"}, notes.Accepted).Note
	changes, err := b.service.Changes(b.t.Context(), start.At, long)
	want := []notes.Change{{At: start.At + 1, Note: first}, {At: start.At + 2, Note: second}}
	if err != nil || !slices.Equal(changes, want) {
		b.t.Fatalf("after second write: %+v, %v; want %+v", changes, err, want)
	}
	assertChangesAppliedAndEmptyWaits(b, start, changes)
}

func assertChangesAppliedAndEmptyWaits(b behaviorCtx, start notes.List, changes []notes.Change) {
	b.t.Helper()
	for _, change := range changes {
		start = start.Apply(change)
	}
	if now := behaviorList(b); start.At != now.At || !slices.Equal(start.Notes, now.Notes) {
		b.t.Fatalf("%+v by its changes, but %+v", start, now)
	}
	if empty, err := b.service.Changes(b.t.Context(), start.At, 0); err != nil || len(empty) != 0 {
		b.t.Fatalf("zero wait: %+v, %v", empty, err)
	}
	if empty, err := b.service.Changes(b.t.Context(), start.At, emptyWait); err != nil || len(empty) != 0 {
		b.t.Fatalf("positive empty wait: %+v, %v", empty, err)
	}
}

func behaviorTooOld(b behaviorCtx) {
	at := behaviorList(b).At
	if _, err := b.service.Changes(b.t.Context(), at+1, 0); !errors.Is(err, notes.ErrTooOld) {
		b.t.Fatalf("ahead: %v", err)
	}
	for i := range 101 {
		behaviorWrite(b, notes.Request{Number: rand.Text(), Text: fmt.Sprint(i)}, notes.Accepted)
	}
	if _, err := b.service.Changes(b.t.Context(), at, 0); !errors.Is(err, notes.ErrTooOld) {
		b.t.Fatalf("far behind: %v", err)
	}
}

// Line is a connection to a server that a test can cut.
type Line struct {
	URL string
	cut atomic.Bool
	// loseAnswer cuts the line after the server has carried out the next write.
	loseAnswer atomic.Bool
	lost       atomic.Pointer[notes.Result]
	context    atomic.Pointer[cancelable]
}

type cancelable struct {
	context.Context
	cancel context.CancelFunc
}

// NewLine returns a line to the server at address.
func NewLine(t *testing.T, address string) *Line {
	t.Helper()
	target, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	l := new(Line)
	l.Restore()
	proxy := &httputil.ReverseProxy{
		// A kept connection to a server that was restarted would lose one more answer.
		Transport:    &http.Transport{DisableKeepAlives: true},
		Rewrite:      func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ErrorHandler: func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) },
		ModifyResponse: func(r *http.Response) error {
			if r.Request.Method != http.MethodPost || !l.loseAnswer.CompareAndSwap(true, false) {
				return nil
			}
			body, err := io.ReadAll(r.Body)
			result := new(notes.Result)
			if err = errors.Join(err, json.Unmarshal(body, result)); err != nil {
				return err
			}
			l.lost.Store(result)
			l.Cut()
			return errors.New("cut")
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l.cut.Load() {
			panic(http.ErrAbortHandler)
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(l.context.Load(), cancel)()
		proxy.ServeHTTP(w, r.WithContext(ctx))
	}))
	server.Config.ErrorLog = nil
	t.Cleanup(func() { l.Cut(); server.Close() })
	l.URL = server.URL
	return l
}

// LoseNextAnswer cuts the line once the server has carried out the next write.
func (l *Line) LoseNextAnswer() { l.loseAnswer.Store(true) }

// Lost returns the answer that was lost, or nil.
func (l *Line) Lost() *notes.Result { return l.lost.Load() }

// Cut ends what is under way and lets nothing through until Restore.
func (l *Line) Cut() {
	l.cut.Store(true)
	l.context.Load().cancel()
}

func (l *Line) Restore() {
	ctx, cancel := context.WithCancel(context.Background())
	l.context.Store(&cancelable{ctx, cancel})
	l.cut.Store(false)
}

// LostAnswer checks proof 8 without a window. service reaches its server over line, and
// restart restarts the server at the same address with the same notes.
func LostAnswer(t *testing.T, service notes.Notes, line *Line, restart func()) {
	ctx, request := t.Context(), notes.Request{Number: rand.Text(), Text: "stored " + rand.Text()}
	line.LoseNextAnswer()
	if r := service.Write(ctx, request); r.Outcome != notes.Unknown || r.Reason == "" {
		t.Fatalf("%+v", r)
	}
	if line.Lost() == nil || line.Lost().Outcome != notes.Accepted {
		t.Fatalf("the server did not store it: %+v", line.Lost())
	}
	if l, err := service.List(ctx); !errors.Is(err, notes.ErrUnreachable) {
		t.Fatalf("%+v, %v", l, err)
	}
	if r := service.Write(ctx, request); r.Outcome != notes.Unknown {
		t.Fatalf("while the line is cut: %+v", r)
	}
	restart()
	line.Restore()
	if r := service.Write(ctx, request); r != *line.Lost() {
		t.Fatalf("%+v, but the lost answer was %+v", r, *line.Lost())
	}
	list, err := service.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := Count(list, request.Text); n != 1 {
		t.Fatalf("stored %d times", n)
	}
}

// Count returns how many notes contain text.
func Count(list notes.List, text string) (n int) {
	for _, note := range list.Notes {
		if strings.Contains(note.Text, text) {
			n++
		}
	}
	return n
}
