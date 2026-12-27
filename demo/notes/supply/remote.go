package supply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/internetisalie/workbench/demo/notes"

	"code.internetisalie.net/glimmer/component"
	"code.internetisalie.net/glimmer/inject"
)

const (
	answerTime = 5 * time.Second // beyond the time a request asks the server to wait
	maxWait    = 30 * time.Second
	maxBody    = 1 << 20
)

// Handler serves service to the clients that FromServer supplies. It knows no users, so
// whoever reaches it can read and write.
func Handler(service notes.Notes) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /notes", func(w http.ResponseWriter, r *http.Request) {
		list, err := service.List(r.Context())
		if list.Notes == nil {
			list.Notes = []notes.Note{} // so that a client can tell none from no answer
		}
		answer(w, list, err)
	})
	mux.HandleFunc("GET /notes/changes", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.Atoi(r.FormValue("after"))
		wait, waitErr := time.ParseDuration(r.FormValue("wait"))
		if err = errors.Join(err, waitErr); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		changes, err := service.Changes(r.Context(), notes.Position(after), min(wait, maxWait))
		if changes == nil {
			changes = []notes.Change{}
		}
		answer(w, changes, err)
	})
	mux.HandleFunc("POST /notes", func(w http.ResponseWriter, r *http.Request) {
		var request notes.Request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer(w, service.Write(r.Context(), request), nil)
	})
	return mux
}

func answer(w http.ResponseWriter, value any, err error) {
	switch {
	case errors.Is(err, notes.ErrTooOld):
		http.Error(w, err.Error(), http.StatusGone)
	case err != nil:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value) // the client notices if it is cut off
	}
}

// FromServer is the table row of an instance whose notes are on the server at address, an
// http or https URL. The client looks for the server at least once every interval.
func FromServer(instance, address, why string, every time.Duration) component.Row {
	return component.Row{
		Instance: instance,
		Why:      why,
		Component: component.Provide("notes from a server", Service, func(c inject.Container) (notes.Notes, error) {
			health, err := inject.Get[*component.Health](c)
			if err != nil {
				return nil, err
			}
			connection := health.Part("connection", false)
			connection.Expect(3*every + answerTime)
			return &client{
				address: address, every: every, ctx: inject.Context(c), connection: connection,
				http: &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}},
			}, nil
		}),
	}
}

// client is notes.Notes by way of a server.
type client struct {
	address    string
	every      time.Duration
	ctx        context.Context
	connection *component.Health
	http       *http.Client
	watch      sync.WaitGroup
}

// Startup does not wait for the server: that it is away is a state, not a failed start.
func (c *client) Startup() error {
	c.watch.Go(func() {
		for c.ctx.Err() == nil {
			_, _ = c.List(c.ctx) // what it finds goes to the health of the connection
			select {
			case <-time.After(c.every):
			case <-c.ctx.Done():
			}
		}
	})
	return nil
}

// Shutdown ends the client and leaves the server alone.
func (c *client) Shutdown() error {
	c.watch.Wait()
	c.http.CloseIdleConnections()
	return nil
}

func (c *client) List(ctx context.Context) (list notes.List, err error) {
	err = c.ask(ctx, 0, http.MethodGet, "/notes", nil, &list, func() bool {
		return list.Notes != nil && !slices.ContainsFunc(list.Notes, incomplete)
	})
	if err != nil {
		return notes.List{}, err
	}
	return list, nil
}

func (c *client) Changes(ctx context.Context, after notes.Position, wait time.Duration) (changes []notes.Change, err error) {
	path := fmt.Sprintf("/notes/changes?after=%d&wait=%s", after, wait)
	err = c.ask(ctx, wait, http.MethodGet, path, nil, &changes, func() bool {
		for i, change := range changes {
			if change.At != after+notes.Position(i+1) || incomplete(change.Note) {
				return false
			}
		}
		return changes != nil
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// Write cannot tell a request that never arrived from one whose answer was lost: also
// when there is no connection, an earlier attempt with this number may have succeeded.
func (c *client) Write(ctx context.Context, request notes.Request) (result notes.Result) {
	if err := request.Check(); err != nil {
		return notes.Result{Outcome: notes.Refused, Reason: err.Error()}
	}
	err := c.ask(ctx, 0, http.MethodPost, "/notes", request, &result, func() bool {
		return result.Outcome == notes.Accepted && !incomplete(result.Note) ||
			(result.Outcome == notes.Refused || result.Outcome == notes.Unknown) && result.Reason != ""
	})
	if err != nil {
		return notes.Result{Outcome: notes.Unknown, Reason: err.Error()}
	}
	return result
}

func incomplete(n notes.Note) bool { return n.ID == "" || n.Text == "" }

var errAnswer = errors.New("the server answered")

// ask sends one request and reports to the health of the connection how it went. An answer
// counts only if usable accepts what was read into into.
func (c *client) ask(ctx context.Context, wait time.Duration, method, path string, body, into any, usable func() bool) error {
	bounded, cancel := context.WithTimeout(ctx, wait+answerTime)
	defer cancel()
	err := c.send(bounded, method, path, body, into)
	if err == nil && !usable() {
		err = fmt.Errorf("%w with something that makes no sense", errAnswer)
	}
	switch {
	case err == nil || errors.Is(err, notes.ErrTooOld):
		c.connection.Report(component.Ready, "")
		return err
	case errors.Is(err, errAnswer): // it can be reached
		c.connection.Report(component.Failed, err.Error())
		return err
	case ctx.Err() == nil: // otherwise the caller gave up, which says nothing about the server
		c.connection.Report(component.Unreachable, err.Error())
	}
	return fmt.Errorf("%w: %w", notes.ErrUnreachable, err)
}

func (c *client) send(ctx context.Context, method, path string, body, into any) error {
	var content bytes.Buffer
	if body != nil { // a server notices that a client has gone only once it has read the body
		if err := json.NewEncoder(&content).Encode(body); err != nil {
			return err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, c.address+path, &content)
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusOK:
		content, err := io.ReadAll(response.Body)
		if err != nil {
			return err // cut off on the way
		}
		if err = json.Unmarshal(content, into); err != nil {
			return fmt.Errorf("%w with something else than notes: %w", errAnswer, err)
		}
		return nil
	case http.StatusGone:
		return notes.ErrTooOld
	default:
		return fmt.Errorf("%w %s", errAnswer, response.Status)
	}
}
