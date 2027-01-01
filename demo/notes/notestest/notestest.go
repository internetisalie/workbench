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

// Behavior checks the contract (proof 7). It knows nothing but the contract, so it is the
// same for every supplier. The service may hold notes already.
func Behavior(t *testing.T, service notes.Notes) {
	ctx := t.Context()
	write := func(t *testing.T, r notes.Request, want notes.Outcome) notes.Result {
		t.Helper()
		result := service.Write(ctx, r)
		if result.Outcome != want {
			t.Fatalf("%+v: %+v, want %s", r, result, want)
		}
		if (result.Reason == "") != (want == notes.Accepted) {
			t.Fatalf("%+v: reason %q", r, result.Reason)
		}
		return result
	}
	list := func(t *testing.T) notes.List {
		t.Helper()
		l, err := service.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	t.Run("add and change", func(t *testing.T) {
		before := list(t)
		note := write(t, notes.Request{Number: rand.Text(), Text: "one"}, notes.Accepted).Note
		if l := list(t); l.At != before.At+1 || !slices.Contains(l.Notes, notes.Note{ID: note.ID, Text: "one"}) {
			t.Fatalf("%+v after %+v", l, before)
		}
		write(t, notes.Request{Number: rand.Text(), ID: note.ID, Text: "two"}, notes.Accepted)
		if l := list(t); len(l.Notes) != len(before.Notes)+1 || !slices.Contains(l.Notes, notes.Note{ID: note.ID, Text: "two"}) {
			t.Fatalf("%+v after %+v", l, before)
		}
	})
	t.Run("a number counts once", func(t *testing.T) {
		request := notes.Request{Number: rand.Text(), Text: "once"}
		first, at := write(t, request, notes.Accepted), list(t).At
		if again := write(t, request, notes.Accepted); again != first {
			t.Fatalf("%+v, then %+v", first, again)
		}
		request.Text = "other"
		write(t, request, notes.Refused)
		if now := list(t).At; now != at {
			t.Fatalf("position %d, then %d", at, now)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		at := list(t).At
		write(t, notes.Request{Text: "no number"}, notes.Refused)
		write(t, notes.Request{Number: rand.Text()}, notes.Refused)
		write(t, notes.Request{Number: rand.Text(), ID: "NOTE-0", Text: "no such note"}, notes.Refused)
		write(t, notes.Request{Number: rand.Text(), Text: strings.Repeat("x", 2<<20)}, notes.Refused)
		write(t, notes.Request{Number: rand.Text(), Text: "\xff"}, notes.Refused)
		write(t, notes.Request{Number: strings.Repeat("1", 2<<20), Text: "long number"}, notes.Refused)
		if now := list(t).At; now != at {
			t.Fatalf("position %d, then %d", at, now)
		}
		// What takes the most room on the way.
		write(t, notes.Request{Number: rand.Text(), Text: strings.Repeat("\x01", notes.MaxText)}, notes.Accepted)
	})
	t.Run("changes", func(t *testing.T) {
		start := list(t)
		first := write(t, notes.Request{Number: rand.Text(), Text: "news"}, notes.Accepted).Note
		changes, err := service.Changes(ctx, start.At, long)
		if err != nil || !slices.Equal(changes, []notes.Change{{At: start.At + 1, Note: first}}) {
			t.Fatalf("after first write: %+v, %v", changes, err)
		}
		write(t, notes.Request{Number: rand.Text(), ID: first.ID, Text: "more"}, notes.Accepted)
		changes, err = service.Changes(ctx, start.At, long)
		if err != nil || len(changes) != 2 {
			t.Fatalf("%+v, %v", changes, err)
		}
		for _, change := range changes {
			start = start.Apply(change)
		}
		if now := list(t); start.At != now.At || !slices.Equal(start.Notes, now.Notes) {
			t.Fatalf("%+v by its changes, but %+v", start, now)
		}
		if changes, err = service.Changes(ctx, start.At, 0); err != nil || len(changes) != 0 {
			t.Fatalf("zero wait: %+v, %v", changes, err)
		}
		if changes, err = service.Changes(ctx, start.At, emptyWait); err != nil || len(changes) != 0 {
			t.Fatalf("positive empty wait: %+v, %v", changes, err)
		}
	})
	t.Run("a position it cannot continue from", func(t *testing.T) {
		at := list(t).At
		if _, err := service.Changes(ctx, at+1, 0); !errors.Is(err, notes.ErrTooOld) {
			t.Fatalf("ahead: %v", err)
		}
		for i := range 101 {
			write(t, notes.Request{Number: rand.Text(), Text: fmt.Sprint(i)}, notes.Accepted)
		}
		if _, err := service.Changes(ctx, at, 0); !errors.Is(err, notes.ErrTooOld) {
			t.Fatalf("far behind: %v", err)
		}
	})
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
