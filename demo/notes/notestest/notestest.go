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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
)

const (
	long      = 20 * time.Second
	emptyWait = 10 * time.Millisecond
	// moreThanKept is one change more than a supplier keeps to continue from.
	moreThanKept = 101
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
	t.Run("waiting for a change", func(t *testing.T) { behaviorWaiting(behaviorCtx{t: t, service: service}) })
	t.Run("a position it cannot continue from", func(t *testing.T) { behaviorTooOld(behaviorCtx{t: t, service: service}) })
}

type reply struct {
	changes []notes.Change
	err     error
}

// follow asks for the changes after a position on a goroutine that ends with the test.
func follow(b behaviorCtx, after notes.Position) <-chan reply {
	ctx, cancel := context.WithCancel(b.t.Context())
	var waiting sync.WaitGroup
	b.t.Cleanup(func() { cancel(); waiting.Wait() })
	replies := make(chan reply, 1)
	waiting.Go(func() {
		changes, err := b.service.Changes(ctx, after, long)
		replies <- reply{changes: changes, err: err}
	})
	return replies
}

// behaviorWaiting asks for changes before there are any. Whether the write comes before or
// after the service starts to wait, the answer is the change.
func behaviorWaiting(b behaviorCtx) {
	before := behaviorList(b)
	replies := follow(b, before.At)
	note := behaviorAcceptedAdd(b, before, notes.Request{Number: rand.Text(), Text: "awaited"}).Note
	want := []notes.Change{{At: before.At + 1, Note: note}}
	if got := <-replies; got.err != nil || !slices.Equal(got.changes, want) {
		b.t.Fatalf("waiting after %d: got (%+v, %v), want %+v", before.At, got.changes, got.err, want)
	}
}

func assertListEqual(b behaviorCtx, got, want notes.List) {
	b.t.Helper()
	if got.At != want.At || !slices.Equal(got.Notes, want.Notes) {
		b.t.Fatalf("list = %+v, want %+v", got, want)
	}
}

func behaviorAcceptedAdd(b behaviorCtx, before notes.List, r notes.Request) notes.Result {
	b.t.Helper()
	res := b.service.Write(b.t.Context(), r)
	if res.Outcome != notes.Accepted || res.Reason != "" || res.Note.ID == "" || res.Note.Text != r.Text {
		b.t.Fatalf("add %+v: got %+v, want accepted with non-empty ID, text %q, empty reason", r, res, r.Text)
	}
	if slices.ContainsFunc(before.Notes, func(n notes.Note) bool { return n.ID == res.Note.ID }) {
		b.t.Fatalf("add %+v: reused existing note ID %q from %+v", r, res.Note.ID, before.Notes)
	}
	return res
}

func behaviorAcceptedEdit(b behaviorCtx, r notes.Request) notes.Result {
	b.t.Helper()
	res := b.service.Write(b.t.Context(), r)
	want := notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: r.ID, Text: r.Text}}
	if res != want {
		b.t.Fatalf("edit %+v: got %+v, want %+v", r, res, want)
	}
	return res
}

func behaviorRefused(b behaviorCtx, r notes.Request, wantReason string) {
	b.t.Helper()
	res := b.service.Write(b.t.Context(), r)
	if res.Outcome != notes.Refused || res.Note != (notes.Note{}) || strings.TrimSpace(res.Reason) == "" {
		b.t.Fatalf("refused %+v: got %+v, want refused with empty note and non-blank reason", r, res)
	}
	if wantReason != "" && res.Reason != wantReason {
		b.t.Fatalf("refused %+v: reason = %q, want %q", r, res.Reason, wantReason)
	}
}

func expectedList(base notes.List, at notes.Position, tail ...notes.Note) notes.List {
	return notes.List{Notes: slices.Concat(base.Notes, tail), At: at}
}

func absentNoteID(existing []notes.Note) string {
	for {
		candidate := "absent-" + rand.Text()
		if !slices.ContainsFunc(existing, func(n notes.Note) bool { return n.ID == candidate }) {
			return candidate
		}
	}
}

func behaviorList(b behaviorCtx) notes.List {
	b.t.Helper()
	list, err := b.service.List(b.t.Context())
	if err != nil {
		b.t.Fatal(err)
	}
	list.Notes = slices.Clone(list.Notes)
	return list
}

func behaviorAddAndChange(b behaviorCtx) {
	before := behaviorList(b)
	first := behaviorAcceptedAdd(b, before, notes.Request{Number: rand.Text(), Text: "one"})
	after1 := expectedList(before, before.At+1, first.Note)
	assertListEqual(b, behaviorList(b), after1)
	second := behaviorAcceptedAdd(b, after1, notes.Request{Number: rand.Text(), Text: "two"})
	assertListEqual(b, behaviorList(b), expectedList(before, before.At+2, first.Note, second.Note))
	edited := behaviorAcceptedEdit(b, notes.Request{Number: rand.Text(), ID: second.Note.ID, Text: "three"})
	assertListEqual(b, behaviorList(b), expectedList(before, before.At+3, first.Note, edited.Note))
}

func behaviorIdempotentNumber(b behaviorCtx) {
	before := behaviorList(b)
	request := notes.Request{Number: rand.Text(), Text: "once"}
	first := behaviorAcceptedAdd(b, before, request)
	wantList := expectedList(before, before.At+1, first.Note)
	assertListEqual(b, behaviorList(b), wantList)
	if again := b.service.Write(b.t.Context(), request); again != first {
		b.t.Fatalf("replay %+v: got %+v, want %+v", request, again, first)
	}
	assertListEqual(b, behaviorList(b), wantList)
	request.Text = "other"
	behaviorRefused(b, request, "")
	assertListEqual(b, behaviorList(b), wantList)
}

func behaviorRefusals(b behaviorCtx) {
	before := behaviorList(b)
	behaviorRefused(b, notes.Request{Text: "no number"}, "a request needs a number and a text")
	behaviorRefused(b, notes.Request{Number: rand.Text()}, "a request needs a number and a text")
	behaviorRefused(b, notes.Request{Number: rand.Text(), ID: absentNoteID(before.Notes), Text: "no such note"}, "")
	behaviorRefused(b, notes.Request{Number: rand.Text(), Text: strings.Repeat("x", 2<<20)}, "the text is longer than 65536 bytes")
	behaviorRefused(b, notes.Request{Number: rand.Text(), Text: "\xff"}, "the request is not valid UTF-8")
	behaviorRefused(b, notes.Request{Number: strings.Repeat("1", 2<<20), Text: "long number"}, "the number or the ID is longer than 128 bytes")
	assertListEqual(b, behaviorList(b), before)
	// What takes the most room on the way.
	maxText := strings.Repeat("\x01", notes.MaxText)
	added := behaviorAcceptedAdd(b, before, notes.Request{Number: rand.Text(), Text: maxText})
	assertListEqual(b, behaviorList(b), expectedList(before, before.At+1, added.Note))
}

func behaviorChanges(b behaviorCtx) {
	start := behaviorList(b)
	first := behaviorAcceptedAdd(b, start, notes.Request{Number: rand.Text(), Text: "keep"}).Note
	assertChangesEqual(b, start.At, []notes.Change{{At: start.At + 1, Note: first}})
	second := behaviorAcceptedAdd(b, expectedList(start, start.At+1, first), notes.Request{Number: rand.Text(), Text: "news"}).Note
	assertChangesEqual(b, start.At, []notes.Change{{At: start.At + 1, Note: first}, {At: start.At + 2, Note: second}})
	assertEditedChangeAndEmptyWaits(b, start, []notes.Note{first, second})
}

func assertEditedChangeAndEmptyWaits(b behaviorCtx, start notes.List, seeded []notes.Note) {
	b.t.Helper()
	edited := behaviorAcceptedEdit(b, notes.Request{Number: rand.Text(), ID: seeded[1].ID, Text: "more"}).Note
	assertChangesEqual(b, start.At, []notes.Change{
		{At: start.At + 1, Note: seeded[0]},
		{At: start.At + 2, Note: seeded[1]},
		{At: start.At + 3, Note: edited},
	})
	want := expectedList(start, start.At+3, seeded[0], edited)
	assertListEqual(b, behaviorList(b), want)
	assertEmptyChangeWaits(b, want.At)
}

func assertChangesEqual(b behaviorCtx, after notes.Position, want []notes.Change) {
	b.t.Helper()
	changes, err := b.service.Changes(b.t.Context(), after, long)
	if err != nil || !slices.Equal(changes, want) {
		b.t.Fatalf("Changes(%d): got (%+v, %v), want %+v", after, changes, err, want)
	}
}

func assertEmptyChangeWaits(b behaviorCtx, at notes.Position) {
	b.t.Helper()
	if empty, err := b.service.Changes(b.t.Context(), at, 0); err != nil || len(empty) != 0 {
		b.t.Fatalf("zero wait: %+v, %v", empty, err)
	}
	if empty, err := b.service.Changes(b.t.Context(), at, emptyWait); err != nil || len(empty) != 0 {
		b.t.Fatalf("positive empty wait: %+v, %v", empty, err)
	}
}

func behaviorTooOld(b behaviorCtx) {
	before := behaviorList(b)
	if ch, err := b.service.Changes(b.t.Context(), before.At+1, 0); !errors.Is(err, notes.ErrTooOld) || len(ch) != 0 {
		b.t.Fatalf("ahead: got (%+v, %v), want empty + %v", ch, err, notes.ErrTooOld)
	}
	added := make([]notes.Note, 0, moreThanKept)
	for i := range moreThanKept {
		seen := expectedList(before, before.At+notes.Position(len(added)), added...)
		added = append(added, behaviorAcceptedAdd(b, seen, notes.Request{Number: rand.Text(), Text: fmt.Sprint(i)}).Note)
	}
	assertListEqual(b, behaviorList(b), expectedList(before, before.At+notes.Position(len(added)), added...))
	if ch, err := b.service.Changes(b.t.Context(), before.At, 0); !errors.Is(err, notes.ErrTooOld) || len(ch) != 0 {
		b.t.Fatalf("far behind: got (%+v, %v), want empty + %v", ch, err, notes.ErrTooOld)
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
	server := httptest.NewServer(cuttable(l, &httputil.ReverseProxy{
		// A kept connection to a server that was restarted would lose one more answer.
		Transport:      &http.Transport{DisableKeepAlives: true},
		Rewrite:        func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ErrorHandler:   func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) },
		ModifyResponse: func(r *http.Response) error { return loseIfAsked(l, r) },
	}))
	server.Config.ErrorLog = nil
	t.Cleanup(func() { l.Cut(); server.Close() })
	l.URL = server.URL
	return l
}

// loseIfAsked cuts l on the answer to a write, if l was asked to lose one.
func loseIfAsked(l *Line, r *http.Response) error {
	if r.Request.Method != http.MethodPost || !l.loseAnswer.CompareAndSwap(true, false) {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	result := new(notes.Result)
	if err = errors.Join(err, json.Unmarshal(body, result)); err != nil {
		return fmt.Errorf("read the answer to lose: %w", err)
	}
	l.lost.Store(result)
	l.Cut()
	return errors.New("cut")
}

// cuttable serves through next until l is cut, and ends what is under way when it is.
func cuttable(l *Line, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l.cut.Load() {
			panic(http.ErrAbortHandler)
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(l.context.Load(), cancel)()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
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
	l.context.Store(&cancelable{Context: ctx, cancel: cancel})
	l.cut.Store(false)
}

// Lossy is a client of a server over a line that a test can cut.
type Lossy struct {
	Service notes.Notes // reaches its server over Line
	Line    *Line
	Restart func() // restarts the server at the same address with the same notes
}

// LostAnswer checks proof 8 without a window.
func LostAnswer(t *testing.T, l Lossy) {
	request := notes.Request{Number: rand.Text(), Text: "stored " + rand.Text()}
	lost := loseAnswer(t, l, request)
	l.Restart()
	l.Line.Restore()
	if r := l.Service.Write(t.Context(), request); r != lost {
		t.Fatalf("%+v, but the lost answer was %+v", r, lost)
	}
	list, err := l.Service.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n := Count(list, request.Text); n != 1 {
		t.Fatalf("stored %d times", n)
	}
}

// loseAnswer has the server store request and cuts the line before the answer, which it
// returns. The line stays cut.
func loseAnswer(t *testing.T, l Lossy, request notes.Request) notes.Result {
	t.Helper()
	ctx := t.Context()
	l.Line.LoseNextAnswer()
	if r := l.Service.Write(ctx, request); r.Outcome != notes.Unknown || r.Reason == "" {
		t.Fatalf("%+v", r)
	}
	lost := l.Line.Lost()
	if lost == nil || lost.Outcome != notes.Accepted {
		t.Fatalf("the server did not store it: %+v", lost)
	}
	if list, err := l.Service.List(ctx); !errors.Is(err, notes.ErrUnreachable) {
		t.Fatalf("%+v, %v", list, err)
	}
	if r := l.Service.Write(ctx, request); r.Outcome != notes.Unknown {
		t.Fatalf("while the line is cut: %+v", r)
	}
	return *lost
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
