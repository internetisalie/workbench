package supply

import (
	"bytes"
	"cmp"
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
)

const (
	answerTime          = 5 * time.Second
	maxWait             = 30 * time.Second
	maxBody             = 1 << 20
	healthExpectFactor  = 3
	connectionPartName  = "connection"
	remoteModuleName    = "notes-server"
	remoteDefaultReason = "notes from a server"
)

// Handler serves service to the clients that FromServer supplies. It knows no users, so
// whoever reaches it can read and write.
func Handler(service notes.Notes) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /notes", func(w http.ResponseWriter, r *http.Request) {
		list, err := service.List(r.Context())
		if list.Notes == nil {
			list.Notes = []notes.Note{}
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
		_ = json.NewEncoder(w).Encode(value)
	}
}

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
	CloseIdleConnections()
}

func newRemoteHTTPClient() httpDoer {
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
}

// FromServer is the row of an instance whose notes are on the server at address, an
// http or https URL. The client looks for the server at least once every interval.
func FromServer(instance, address, why string, every time.Duration) Row {
	return Row{Instance: instance, Module: inject.NewModule(remoteModuleName,
		inject.Provide[notes.Notes](func(health *observe.Health, timeout timeoutFunc) (notes.Notes, error) {
			return newClient(clientOptions{
				address: address,
				every:   every,
				health:  health,
				timeout: timeout,
				http:    newRemoteHTTPClient(),
			})
		}, inject.Note(cmp.Or(why, remoteDefaultReason))),
		inject.Offers[notes.Notes](),
	)}
}

type clientOptions struct {
	address string
	every   time.Duration
	health  *observe.Health
	timeout timeoutFunc
	http    httpDoer
}

func newClient(opts clientOptions) (notes.Notes, error) {
	if opts.health == nil {
		return nil, fmt.Errorf("new client: health: %w", ErrNilComponent)
	}
	if opts.timeout == nil {
		return nil, fmt.Errorf("new client: timeout: %w", ErrNilComponent)
	}
	if opts.http == nil {
		return nil, fmt.Errorf("new client: http client: %w", ErrNilComponent)
	}
	connection := opts.health.Part(connectionPartName, false)
	connection.Expect(healthExpectFactor*opts.every + answerTime)
	return &client{
		every: opts.every,
		rpc: &remoteRPC{
			address:    opts.address,
			connection: connection,
			http:       opts.http,
			timeout:    opts.timeout,
		},
	}, nil
}

// client is notes.Notes by way of a server.
type client struct {
	every time.Duration
	rpc   *remoteRPC
	watch sync.WaitGroup
}

// StartupContext polls the server health until ctx ends.
func (c *client) StartupContext(ctx context.Context) error {
	c.watch.Go(func() {
		defer recoverHealthWatch(c.rpc.connection)
		c.rpc.pollHealth(ctx, c.every, c.List)
	})
	return nil
}

// Shutdown ends the client and leaves the server alone.
func (c *client) Shutdown() error {
	c.watch.Wait()
	c.rpc.http.CloseIdleConnections()
	return nil
}

func (c *client) List(ctx context.Context) (notes.List, error) {
	var list notes.List
	err := c.rpc.ask(ctx, askRequest{
		method: http.MethodGet,
		path:   "/notes",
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
		path:   fmt.Sprintf("/notes/changes?after=%d&wait=%s", after, wait),
		into:   &changes,
		usable: func() bool { return validChanges(after, changes) },
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// Write treats transport or unusable answers as unknown because an earlier attempt may have committed.
func (c *client) Write(ctx context.Context, request notes.Request) notes.Result {
	if err := request.Check(); err != nil {
		return notes.Result{Outcome: notes.Refused, Reason: err.Error()}
	}
	var result notes.Result
	err := c.rpc.ask(ctx, askRequest{
		method: http.MethodPost,
		path:   "/notes",
		body:   request,
		into:   &result,
		usable: func() bool { return validWriteResult(result) },
	})
	if err != nil {
		return notes.Result{Outcome: notes.Unknown, Reason: err.Error()}
	}
	return result
}

func validChanges(after notes.Position, changes []notes.Change) bool {
	if changes == nil {
		return false
	}
	for i := range changes {
		if changes[i].At != after+notes.Position(i+1) || incomplete(changes[i].Note) {
			return false
		}
	}
	return true
}

func validWriteResult(result notes.Result) bool {
	if result.Outcome == notes.Accepted && !incomplete(result.Note) {
		return true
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
	usable func() bool
}

type remoteRPC struct {
	address    string
	connection *observe.Health
	http       httpDoer
	timeout    timeoutFunc
}

func recoverHealthWatch(connection *observe.Health) {
	if v := recover(); v != nil {
		connection.Report(observe.Failed, fmt.Sprintf("health watcher panicked: %v", v))
	}
}

func (r *remoteRPC) pollHealth(ctx context.Context, every time.Duration, check func(context.Context) (notes.List, error)) {
	for ctx.Err() == nil {
		_, _ = check(ctx)
		if !waitWithTimeout(ctx, r.timeout, every) {
			return
		}
	}
}

func waitWithTimeout(ctx context.Context, timeout timeoutFunc, delay time.Duration) bool {
	waitCtx, cancel := timeout(ctx, delay)
	defer cancel()
	<-waitCtx.Done()
	return ctx.Err() == nil
}

func (r *remoteRPC) ask(ctx context.Context, req askRequest) error {
	budget := max(req.wait, 0) + answerTime
	bounded, cancel := r.timeout(ctx, budget)
	defer cancel()
	err := r.send(bounded, req)
	if err == nil && !req.usable() {
		err = fmt.Errorf("%w with something that makes no sense", errAnswer)
	}
	return reportConnection(ctx, r.connection, err)
}

func reportConnection(ctx context.Context, connection *observe.Health, err error) error {
	switch {
	case err == nil || errors.Is(err, notes.ErrTooOld):
		connection.Report(observe.Ready, "")
		return err
	case errors.Is(err, errAnswer):
		connection.Report(observe.Failed, err.Error())
		return err
	case ctx.Err() == nil:
		connection.Report(observe.Unreachable, err.Error())
	}
	return fmt.Errorf("%w: %w", notes.ErrUnreachable, err)
}

func (r *remoteRPC) send(ctx context.Context, req askRequest) error {
	var content bytes.Buffer
	if req.body != nil {
		if err := json.NewEncoder(&content).Encode(req.body); err != nil {
			return err
		}
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.method, r.address+req.path, &content)
	if err != nil {
		return err
	}
	response, err := r.http.Do(httpReq)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	return decodeRemoteResponse(response, req.into)
}

func decodeRemoteResponse(response *http.Response, into any) error {
	switch response.StatusCode {
	case http.StatusOK:
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(body, into); err != nil {
			return fmt.Errorf("%w with something else than notes: %w", errAnswer, err)
		}
		return nil
	case http.StatusGone:
		return notes.ErrTooOld
	default:
		return fmt.Errorf("%w %s", errAnswer, response.Status)
	}
}
