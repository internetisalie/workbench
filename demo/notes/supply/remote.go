// Package supply has the demo's supplier of notes on a server, the handler that serves notes
// to it, and a view of the notes of a running child.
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

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
	"code.internetisalie.net/glimmer/log"
)

const (
	answerTime = 5 * time.Second // beyond the time a request asks the server to wait
	maxWait    = 30 * time.Second
	maxBody    = 1 << 20

	expectedPolls = 3 // how many polls may be missed before the connection counts as silent

	notesPath   = "/notes"
	changesPath = "/notes/changes"
)

// Handler serves service to the clients that FromServer supplies. It knows no users, so
// whoever reaches it can read and write.
func Handler(service notes.Notes) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+notesPath, serveList(service))
	mux.HandleFunc("GET "+changesPath, serveChanges(service))
	mux.HandleFunc("POST "+notesPath, serveWrite(service))
	return mux
}

func serveList(service notes.Notes) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		list, err := service.List(r.Context())
		if list.Notes == nil {
			list.Notes = []notes.Note{} // so that a client can tell none from no answer
		}
		answer(w, list, err)
	}
}

func serveChanges(service notes.Notes) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
	}
}

func serveWrite(service notes.Notes) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request notes.Request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer(w, service.Write(r.Context(), request), nil)
	}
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

// FromServer is the component for the notes on the server at address, an http or https URL.
// It offers notes.Notes. The client looks for the server at least once every interval.
func FromServer(address string, every time.Duration) *inject.Module {
	return inject.NewModule(log.PackageLoggerName(1),
		inject.Provide[notes.Notes](func(health *observe.Health) (notes.Notes, error) {
			return newClient(clientOptions{
				address: address,
				every:   every,
				health:  health,
				timeout: context.WithTimeout,
				http:    &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}},
			})
		}, inject.Note("notes from a server")),
		inject.Offers[notes.Notes](),
	)
}

var errNilComponent = errors.New("nil component")

type timeoutFunc = func(context.Context, time.Duration) (context.Context, context.CancelFunc)

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
	CloseIdleConnections()
}

type reporter interface {
	Report(observe.State, string)
}

type clientOptions struct {
	address string
	every   time.Duration
	health  *observe.Health
	timeout timeoutFunc // bounds each request and the pause between two polls
	http    httpDoer
}

func newClient(options clientOptions) (*client, error) {
	switch {
	case options.health == nil:
		return nil, fmt.Errorf("new client: health: %w", errNilComponent)
	case options.timeout == nil:
		return nil, fmt.Errorf("new client: timeout: %w", errNilComponent)
	case options.http == nil:
		return nil, fmt.Errorf("new client: http client: %w", errNilComponent)
	}
	connection := options.health.Part("connection", false)
	connection.Expect(expectedPolls*options.every + answerTime)
	return &client{
		every: options.every,
		rpc: &remoteRPC{
			address: options.address, connection: connection,
			http: options.http, timeout: options.timeout,
		},
	}, nil
}

// client is notes.Notes by way of a server.
type client struct {
	every time.Duration
	rpc   *remoteRPC
	watch sync.WaitGroup
}

// StartupContext polls the server until ctx ends, so that the health of the connection is
// known. It does not wait for the server: that it is away is a state, not a failed start.
func (c *client) StartupContext(ctx context.Context) error {
	c.watch.Go(func() {
		defer recoverPoll(c.rpc.connection)
		for ctx.Err() == nil {
			_, _ = c.List(ctx) // what it finds goes to the health of the connection
			pause, cancel := c.rpc.timeout(ctx, c.every)
			<-pause.Done()
			cancel()
		}
	})
	return nil
}

// Shutdown ends the client and leaves the server alone.
func (c *client) Shutdown() error {
	c.watch.Wait()
	c.rpc.http.CloseIdleConnections()
	return nil
}

func recoverPoll(connection reporter) {
	if v := recover(); v != nil {
		connection.Report(observe.Failed, fmt.Sprintf("health watcher panicked: %v", v))
	}
}

func (c *client) List(ctx context.Context) (notes.List, error) {
	var list notes.List
	err := c.rpc.ask(ctx, askRequest{
		method: http.MethodGet,
		path:   notesPath,
		into:   &list,
		usable: func() bool { return list.Notes != nil && !slices.ContainsFunc(list.Notes, incomplete) },
	})
	if err != nil {
		return notes.List{}, err
	}
	return list, nil
}

func (c *client) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	var changes []notes.Change
	err := c.rpc.ask(ctx, askRequest{
		wait:   wait,
		method: http.MethodGet,
		path:   fmt.Sprintf("%s?after=%d&wait=%s", changesPath, after, wait),
		into:   &changes,
		usable: func() bool { return validChanges(after, changes) },
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// Write cannot tell a request that never arrived from one whose answer was lost: also
// when there is no connection, an earlier attempt with this number may have succeeded.
func (c *client) Write(ctx context.Context, request notes.Request) notes.Result {
	if err := request.Check(); err != nil {
		return notes.Result{Outcome: notes.Refused, Reason: err.Error()}
	}
	var result notes.Result
	err := c.rpc.ask(ctx, askRequest{
		method: http.MethodPost,
		path:   notesPath,
		body:   request,
		into:   &result,
		usable: func() bool { return validResult(result) },
	})
	if err != nil {
		return notes.Result{Outcome: notes.Unknown, Reason: err.Error()}
	}
	return result
}

func validChanges(after notes.Position, changes []notes.Change) bool {
	for i, change := range changes {
		if change.At != after+notes.Position(i+1) || incomplete(change.Note) {
			return false
		}
	}
	return changes != nil
}

func validResult(result notes.Result) bool {
	if result.Outcome == notes.Accepted {
		return !incomplete(result.Note)
	}
	return (result.Outcome == notes.Refused || result.Outcome == notes.Unknown) && result.Reason != ""
}

func incomplete(n notes.Note) bool { return n.ID == "" || n.Text == "" }

var errAnswer = errors.New("the server answered")

type askRequest struct {
	wait   time.Duration
	method string
	path   string
	body   any
	into   any
	usable func() bool // whether what was read into into counts as an answer
}

type remoteRPC struct {
	address    string
	connection reporter
	http       httpDoer
	timeout    timeoutFunc
}

// ask sends one request and reports to the health of the connection how it went.
func (r *remoteRPC) ask(ctx context.Context, request askRequest) error {
	bounded, cancel := r.timeout(ctx, max(request.wait, 0)+answerTime)
	defer cancel()
	err := r.send(bounded, request)
	if err == nil && !request.usable() {
		err = fmt.Errorf("%w with something that makes no sense", errAnswer)
	}
	switch {
	case err == nil || errors.Is(err, notes.ErrTooOld):
		r.connection.Report(observe.Ready, "")
		return err
	case errors.Is(err, errAnswer): // it can be reached
		r.connection.Report(observe.Failed, err.Error())
		return err
	case ctx.Err() == nil: // otherwise the caller gave up, which says nothing about the server
		r.connection.Report(observe.Unreachable, err.Error())
	}
	return fmt.Errorf("%w: %w", notes.ErrUnreachable, err)
}

func (r *remoteRPC) send(ctx context.Context, request askRequest) error {
	var content bytes.Buffer
	if request.body != nil { // a server notices that a client has gone only once it has read the body
		if err := json.NewEncoder(&content).Encode(request.body); err != nil {
			return fmt.Errorf("encode the request: %w", err)
		}
	}
	outgoing, err := http.NewRequestWithContext(ctx, request.method, r.address+request.path, &content)
	if err != nil {
		return fmt.Errorf("build the request: %w", err)
	}
	response, err := r.http.Do(outgoing)
	if err != nil {
		return fmt.Errorf("send the request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	return decodeResponse(response, request.into)
}

func decodeResponse(response *http.Response, into any) error {
	switch response.StatusCode {
	case http.StatusOK:
		content, err := io.ReadAll(response.Body)
		if err != nil {
			return fmt.Errorf("read the answer: %w", err) // cut off on the way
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
