package supply

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"code.internetisalie.net/glimmer/inject/v2/observe"
)

type report struct {
	state  observe.State
	reason string
}

// reports keeps what was reported. It is read once the reporter has ended.
type reports []report

func (r *reports) Report(state observe.State, reason string) {
	*r = append(*r, report{state: state, reason: reason})
}

type panicking struct{}

func (panicking) Do(*http.Request) (*http.Response, error) { panic("no transport") }
func (panicking) CloseIdleConnections()                    {}

func TestPanicOfThePollerIsFailedHealth(t *testing.T) {
	var got reports
	c := &client{every: time.Hour, rpc: &remoteRPC{
		address: "http://notes.invalid", connection: &got, http: panicking{}, timeout: context.WithTimeout,
	}}
	if err := c.StartupContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Shutdown(); err != nil { // returns once the poller has ended
		t.Fatal(err)
	}
	if want := (reports{{state: observe.Failed, reason: "health watcher panicked: no transport"}}); !slices.Equal(got, want) {
		t.Fatalf("reported %+v, want %+v", got, want)
	}
}

func TestClientNeedsEveryComponent(t *testing.T) {
	complete := clientOptions{health: new(observe.Health), timeout: context.WithTimeout, http: panicking{}}
	tests := []struct {
		name   string
		remove func(*clientOptions)
	}{
		{name: "health", remove: func(o *clientOptions) { o.health = nil }},
		{name: "timeout", remove: func(o *clientOptions) { o.timeout = nil }},
		{name: "http client", remove: func(o *clientOptions) { o.http = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			options := complete
			tt.remove(&options)
			got, err := newClient(options)
			if got != nil || !errors.Is(err, errNilComponent) {
				t.Fatalf("newClient = (%v, %v), want nil and %v", got, err, errNilComponent)
			}
		})
	}
}
