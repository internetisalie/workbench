package supply

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/internal/fileowner"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	testDeadline         = 10 * time.Second
	testContentionWait   = 2 * time.Second
	testWaitBudget       = 5 * time.Second
	testPollEvery        = 20 * time.Millisecond
	testClockBuf         = 32
	testExpectedReads    = 2
	testSpuriousWakeLast = 5
	testPriorityTrials   = 64
	seedJournal          = "{\"request\":{\"number\":\"A\",\"text\":\"tea\"},\"note\":{\"id\":\"NOTE-1\",\"text\":\"tea\"}}\n{\"request\":"
)

var errUnexpectedReread = errors.New("unexpected reread on stale wake channel")

type waitHandle struct {
	delay  time.Duration
	expire func()
}

type fakeClock struct {
	waits   chan waitHandle
	mu      sync.Mutex
	pending []func()
	closed  bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{waits: make(chan waitHandle, testClockBuf)}
}

func (f *fakeClock) timeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	child, cancel := context.WithCancelCause(parent)
	expire := func() { cancel(context.DeadlineExceeded) }
	f.mu.Lock()
	closed := f.closed
	if !closed {
		f.pending = append(f.pending, expire)
	}
	f.mu.Unlock()
	if closed {
		expire()
		return child, func() { cancel(context.Canceled) }
	}
	f.waits <- waitHandle{delay: d, expire: expire}
	return child, func() { cancel(context.Canceled) }
}

func (f *fakeClock) expireAll() {
	f.mu.Lock()
	f.closed = true
	pending := f.pending
	f.pending = nil
	f.mu.Unlock()
	for _, expire := range pending {
		expire()
	}
}

type controllableDeadline struct {
	done    chan struct{}
	expired atomic.Bool
}

func newControllableDeadline() *controllableDeadline {
	return &controllableDeadline{done: make(chan struct{})}
}

func (*controllableDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *controllableDeadline) Done() <-chan struct{}     { return c.done }
func (*controllableDeadline) Value(any) any               { return nil }

func (c *controllableDeadline) Err() error {
	if c.expired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *controllableDeadline) expire() {
	if c.expired.CompareAndSwap(false, true) {
		close(c.done)
	}
}

func registerTeardown(t *testing.T, wg *sync.WaitGroup, clock *fakeClock) {
	t.Helper()
	t.Cleanup(wg.Wait)
	t.Cleanup(clock.expireAll)
}

func nextWait(t *testing.T, clock *fakeClock, want time.Duration) waitHandle {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testDeadline)
	defer cancel()
	select {
	case h := <-clock.waits:
		if h.delay != want {
			t.Fatalf("timeout delay = %v, want %v", h.delay, want)
		}
		return h
	case <-waitCtx.Done():
		t.Fatalf("timed out waiting for timeout(%v)", want)
		return waitHandle{}
	}
}

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (e *eventLog) add(name string) {
	e.mu.Lock()
	e.events = append(e.events, name)
	e.mu.Unlock()
}

func (e *eventLog) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.events)
}

type recordingHandler struct {
	events *eventLog
	mu     sync.Mutex
	msgs   []string
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.msgs = append(h.msgs, r.Message)
	h.mu.Unlock()
	if h.events != nil && r.Message == "stop-settled" {
		h.events.add("observer-flushed")
	}
	return nil
}

func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordingHandler) has(msg string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.msgs, msg)
}

type heldProvider struct {
	entered   chan struct{}
	release   chan struct{}
	stops     *atomic.Int32
	events    *eventLog
	stopErr   error
	logger    *slog.Logger
	enterOnce sync.Once
}

func (p *heldProvider) List(context.Context) (notes.List, error) {
	p.enterOnce.Do(func() { close(p.entered) })
	<-p.release
	if p.events != nil {
		p.events.add("call-returned")
	}
	return notes.List{}, nil
}

func (p *heldProvider) Changes(context.Context, notes.Position, time.Duration) ([]notes.Change, error) {
	return nil, nil
}

func (p *heldProvider) Write(context.Context, notes.Request) notes.Result {
	return notes.Result{Outcome: notes.Refused, Reason: "unused"}
}

func (p *heldProvider) Shutdown() error {
	p.stops.Add(1)
	if p.events != nil {
		p.events.add("shutdown")
	}
	if p.logger != nil {
		p.logger.Info("stop-settled")
	}
	return p.stopErr
}

func heldRow(instance string, provider *heldProvider) Row {
	return Row{
		Instance: instance,
		Module: inject.NewModule("held-notes",
			inject.Provide[notes.Notes](func(logger *slog.Logger) notes.Notes {
				provider.logger = logger
				return provider
			}),
			inject.Offers[notes.Notes](),
		),
	}
}

// loom:tc LDT-065-REQ#TC-23
func TestHostCloseExpiredAndConcurrentCallersSettleOnce(t *testing.T) {
	tc := setupHeldCloseCase(t, nil)
	var wg sync.WaitGroup
	registerTeardown(t, &wg, tc.clock)
	tc.releaseFn = closeOnce(t, tc.release)
	heldDone := startHeldCall(&wg, Of(tc.host, "Work"))
	awaitSignal(t, tc.entered, "admitted call did not enter")
	verifyConcurrentCloseOverruns(t, &wg, tc)
	if err := readErrOutcome(t, heldDone, "held call did not return"); err != nil {
		t.Fatalf("held call err = %v, want nil", err)
	}
	wantOrder := []string{"call-returned", "shutdown", "observer-flushed"}
	if got := tc.logs.events.snapshot(); !slices.Equal(got, wantOrder) {
		t.Fatalf("release order = %v, want %v", got, wantOrder)
	}
}

type closeOverrunCase struct {
	host      *Host
	clock     *fakeClock
	logs      *recordingHandler
	stops     *atomic.Int32
	entered   chan struct{}
	release   chan struct{}
	releaseFn func()
}

func setupHeldCloseCase(t *testing.T, stopErr error) closeOverrunCase {
	t.Helper()
	clock := newFakeClock()
	logs := &recordingHandler{events: &eventLog{}}
	provider := &heldProvider{
		entered: make(chan struct{}), release: make(chan struct{}),
		stops: &atomic.Int32{}, events: logs.events, stopErr: stopErr,
	}
	host := startControlledHost(t, hostConfig{
		name: "demo", log: logs, timeout: clock.timeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{heldRow("Work", provider)},
	})
	return closeOverrunCase{
		host: host, clock: clock, logs: logs, stops: provider.stops,
		entered: provider.entered, release: provider.release,
	}
}

type overrunHandles struct {
	w1          waitHandle
	errCh1      <-chan errOutcome
	cancelShort context.CancelFunc
	errCh2      <-chan errOutcome
}

func verifyConcurrentCloseOverruns(t *testing.T, wg *sync.WaitGroup, tc closeOverrunCase) {
	t.Helper()
	shortCtx, cancelShort := context.WithCancel(t.Context())
	defer cancelShort()
	errCh1 := startCloseCall(t.Context(), wg, tc.host)
	w1 := nextWait(t, tc.clock, defaultCloseTimeout)
	errCh2 := startCloseCall(shortCtx, wg, tc.host)
	_ = nextWait(t, tc.clock, defaultCloseTimeout)
	assertExpiredAndCanceledClose(t, overrunHandles{
		w1: w1, errCh1: errCh1, cancelShort: cancelShort, errCh2: errCh2,
	})
	assertNoEarlySettlement(t, tc.stops, tc.logs)
	tc.releaseFn()
	if err := tc.host.Close(context.Background()); err != nil {
		t.Fatalf("settled Close() = %v, want nil", err)
	}
	assertSettledOnce(t, tc.stops, tc.logs)
}

func assertExpiredAndCanceledClose(t *testing.T, h overrunHandles) {
	t.Helper()
	h.w1.expire()
	err1 := readErrOutcome(t, h.errCh1, "first caller did not expire")
	if !errors.Is(err1, inject.ErrNotStopped) || errors.Is(err1, context.DeadlineExceeded) {
		t.Fatalf("caller 1 err = %v, want ErrNotStopped without DeadlineExceeded", err1)
	}
	h.cancelShort()
	err2 := readErrOutcome(t, h.errCh2, "second caller did not cancel")
	if !errors.Is(err2, inject.ErrNotStopped) || !errors.Is(err2, context.Canceled) {
		t.Fatalf("caller 2 err = %v, want ErrNotStopped + Canceled", err2)
	}
}

func assertNoEarlySettlement(t *testing.T, stops *atomic.Int32, logs *recordingHandler) {
	t.Helper()
	if got := stops.Load(); got != 0 {
		t.Fatalf("Shutdown ran %d times before admitted call released", got)
	}
	if logs.has("stop-settled") {
		t.Fatal("observer saw stop-settled before admitted call released")
	}
}

func assertSettledOnce(t *testing.T, stops *atomic.Int32, logs *recordingHandler) {
	t.Helper()
	if got := stops.Load(); got != 1 {
		t.Fatalf("Shutdown count = %d, want 1", got)
	}
	if !logs.has("stop-settled") {
		t.Fatal("observer missed stop-settled log from Shutdown")
	}
}

// loom:tc LDT-065-REQ#TC-23
func TestHostClosePreservesStopErrorAfterOverrun(t *testing.T) {
	stopSentinel := errors.New("storage close failed")
	tc := setupHeldCloseCase(t, stopSentinel)
	var wg sync.WaitGroup
	registerTeardown(t, &wg, tc.clock)
	tc.releaseFn = closeOnce(t, tc.release)
	heldDone := startHeldCall(&wg, Of(tc.host, "Work"))
	awaitSignal(t, tc.entered, "admitted call did not enter")
	assertOverrunPreservesStopErr(t, &wg, overrunStopCheck{tc: tc, wantErr: stopSentinel})
	if err := readErrOutcome(t, heldDone, "held call did not return"); err != nil {
		t.Fatalf("held call err = %v, want nil", err)
	}
}

type overrunStopCheck struct {
	tc      closeOverrunCase
	wantErr error
}

func assertOverrunPreservesStopErr(t *testing.T, wg *sync.WaitGroup, check overrunStopCheck) {
	t.Helper()
	errCh := startCloseCall(t.Context(), wg, check.tc.host)
	nextWait(t, check.tc.clock, defaultCloseTimeout).expire()
	if err := readErrOutcome(t, errCh, "close caller did not expire"); !errors.Is(err, inject.ErrNotStopped) {
		t.Fatalf("overrun err = %v, want ErrNotStopped", err)
	}
	check.tc.releaseFn()
	if err := check.tc.host.Close(context.Background()); !errors.Is(err, check.wantErr) {
		t.Fatalf("settled Close() = %v, want %v", err, check.wantErr)
	}
	if got := check.tc.stops.Load(); got != 1 {
		t.Fatalf("Shutdown count = %d, want 1", got)
	}
}

type raceSettler struct {
	mu           sync.Mutex
	calls        int
	stopEffects  int
	state        inject.State
	firstErr     error
	settleErr    error
	flipOnReturn bool
}

func (r *raceSettler) Close(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.calls == 1 {
		r.stopEffects = 1
		if r.flipOnReturn {
			r.state = inject.StateClosed
		}
		return r.firstErr
	}
	r.state = inject.StateClosed
	return r.settleErr
}

func (r *raceSettler) State() inject.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// loom:tc LDT-065-REQ#TC-23
func TestCloseSettlementPreservesStopErrorAndOverrun(t *testing.T) {
	t.Run("settleContainerClose reads final error after between-Close-and-State settlement", testSettleBetweenCloseAndState)
	t.Run("settleContainerClose loops while StateClosing then preserves error and overrun", testSettleWhileClosingThenError)
	t.Run("settleContainerClose terminates when stop hook returns ErrNotStopped", testSettleStopHookReturningErrNotStopped)
	t.Run("closeChildBounded handles between-Close-and-State and StateClosing", testCloseChildBoundedRaceAndPending)
	t.Run("hostCloser.settle preserves stop error and root overrun without text matching", testHostCloserSettlePreservesBoth)
	t.Run("hostCloser.settle preserves root overrun when container close returns stop error alone", testHostCloserSettlePreservesRootOverrun)
}

func testSettleBetweenCloseAndState(t *testing.T) {
	stopErr := errors.New("storage close failed")
	settler := &raceSettler{
		state: inject.StateClosing, firstErr: inject.ErrNotStopped, settleErr: stopErr, flipOnReturn: true,
	}
	finalErr, overrunErr := settleContainerClose(settler)
	if !errors.Is(finalErr, stopErr) || !errors.Is(overrunErr, inject.ErrNotStopped) {
		t.Fatalf("settleContainerClose = (%v, %v), want (%v, %v)", finalErr, overrunErr, stopErr, inject.ErrNotStopped)
	}
	if settler.calls != testExpectedReads || settler.stopEffects != 1 {
		t.Fatalf("calls=%d stopEffects=%d, want 2 and 1", settler.calls, settler.stopEffects)
	}
}

func testSettleWhileClosingThenError(t *testing.T) {
	stopErr := errors.New("child stop failed")
	settler := &raceSettler{
		state: inject.StateClosing, firstErr: inject.ErrNotStopped, settleErr: stopErr,
	}
	finalErr, overrunErr := settleContainerClose(settler)
	if !errors.Is(finalErr, stopErr) || !errors.Is(overrunErr, inject.ErrNotStopped) {
		t.Fatalf("settleContainerClose = (%v, %v), want (%v, %v)", finalErr, overrunErr, stopErr, inject.ErrNotStopped)
	}
	if settler.calls != testExpectedReads || settler.stopEffects != 1 {
		t.Fatalf("calls=%d stopEffects=%d, want 2 and 1", settler.calls, settler.stopEffects)
	}
}

func testSettleStopHookReturningErrNotStopped(t *testing.T) {
	hookErr := errors.Join(errors.New("hook stop"), inject.ErrNotStopped)
	settler := &raceSettler{
		state: inject.StateClosed, firstErr: hookErr, settleErr: hookErr,
	}
	finalErr, overrunErr := settleContainerClose(settler)
	if !errors.Is(finalErr, hookErr) || overrunErr != nil {
		t.Fatalf("settleContainerClose = (%v, %v), want (%v, nil)", finalErr, overrunErr, hookErr)
	}
	if settler.calls != testExpectedReads || settler.stopEffects != 1 {
		t.Fatalf("calls=%d stopEffects=%d, want 2 and 1", settler.calls, settler.stopEffects)
	}
}

func testCloseChildBoundedRaceAndPending(t *testing.T) {
	stopErr := errors.New("child close failed")
	raced := &raceSettler{
		state: inject.StateClosing, firstErr: inject.ErrNotStopped, settleErr: stopErr, flipOnReturn: true,
	}
	settled, err := closeChildBounded(t.Context(), raced)
	if !settled || !errors.Is(err, stopErr) || !errors.Is(err, inject.ErrNotStopped) || raced.stopEffects != 1 {
		t.Fatalf("closeChildBounded(raced) = (%v, %v, effects=%d), want true + stopErr + ErrNotStopped", settled, err, raced.stopEffects)
	}
	stillClosing := &raceSettler{
		state: inject.StateClosing, firstErr: inject.ErrNotStopped, settleErr: stopErr,
	}
	settled, err = closeChildBounded(t.Context(), stillClosing)
	if settled || !errors.Is(err, inject.ErrNotStopped) || errors.Is(err, stopErr) {
		t.Fatalf("closeChildBounded(closing) = (%v, %v), want false + ErrNotStopped only", settled, err)
	}
}

func testHostCloserSettlePreservesBoth(t *testing.T) {
	stopErr := errors.New("distinct stop sentinel")
	settler := &raceSettler{
		state: inject.StateClosing, firstErr: inject.ErrNotStopped, settleErr: stopErr, flipOnReturn: true,
	}
	closer := &hostCloser{settled: make(chan struct{}), rootErr: make(chan rootOutcome, 1)}
	closer.rootErr <- rootOutcome{err: inject.ErrNotStopped, cmdReturned: true}
	closer.begin(settler, observe.New(nil))
	err := closer.wait(t.Context(), "demo", context.WithTimeout)
	if !errors.Is(err, stopErr) || !errors.Is(err, inject.ErrNotStopped) {
		t.Fatalf("closer.wait() = %v, want both %v and %v", err, stopErr, inject.ErrNotStopped)
	}
	if settler.calls != testExpectedReads || settler.stopEffects != 1 {
		t.Fatalf("calls=%d stopEffects=%d, want 2 and 1", settler.calls, settler.stopEffects)
	}
}

func testHostCloserSettlePreservesRootOverrun(t *testing.T) {
	stopErr := errors.New("root close stop error")
	settler := &raceSettler{state: inject.StateClosed, firstErr: stopErr, settleErr: stopErr}
	closer := &hostCloser{settled: make(chan struct{}), rootErr: make(chan rootOutcome, 1)}
	closer.rootErr <- rootOutcome{err: inject.ErrNotStopped, cmdReturned: true}
	closer.begin(settler, observe.New(nil))
	err := closer.wait(t.Context(), "demo", context.WithTimeout)
	if !errors.Is(err, stopErr) || !errors.Is(err, inject.ErrNotStopped) {
		t.Fatalf("closer.wait() = %v, want both %v and %v", err, stopErr, inject.ErrNotStopped)
	}
}

// loom:tc LDT-065-REQ#TC-29
func TestAliasDetectionPrecedesLockCalls(t *testing.T) {
	pairs := [][2]string{{"Work", "Home"}, {"Work", "Shared"}, {"Home", "Shared"}}
	kinds := []string{"identical", "dot", "symlink", "hardlink"}
	for _, pair := range pairs {
		for _, kind := range kinds {
			name := pair[0] + "-" + pair[1] + "-" + kind
			t.Run(name, func(t *testing.T) { assertPairAliasFailsBeforeLocking(t, pair, kind) })
		}
	}
	for _, kind := range kinds {
		t.Run("all-three-"+kind, func(t *testing.T) { assertTripleAliasFailsBeforeLocking(t, kind) })
	}
}

func assertPairAliasFailsBeforeLocking(t *testing.T, pair [2]string, kind string) {
	t.Helper()
	dir := t.TempDir()
	basePath, otherPath := filepath.Join(dir, "base.notes"), filepath.Join(dir, "other.notes")
	writeSeedFile(t, basePath, seedJournal)
	writeSeedFile(t, otherPath, seedJournal)
	paths := map[string]string{"Work": otherPath, "Home": otherPath, "Shared": otherPath}
	paths[pair[0]], paths[pair[1]] = basePath, buildAliasPath(t, basePath, aliasTarget{kind: kind, tag: "b"})
	assertZeroLockAliasFailure(t, zeroLockCase{
		rows:     []Row{InFile("Work", paths["Work"], ""), InFile("Home", paths["Home"], ""), InFile("Shared", paths["Shared"], "")},
		wantRows: []string{pair[0], pair[1]},
		paths:    []string{basePath, otherPath},
	})
}

func assertTripleAliasFailsBeforeLocking(t *testing.T, kind string) {
	t.Helper()
	basePath := filepath.Join(t.TempDir(), "all.notes")
	writeSeedFile(t, basePath, seedJournal)
	homePath := buildAliasPath(t, basePath, aliasTarget{kind: kind, tag: "home"})
	sharedPath := buildAliasPath(t, basePath, aliasTarget{kind: kind, tag: "shared"})
	assertZeroLockAliasFailure(t, zeroLockCase{
		rows:     []Row{InFile("Work", basePath, ""), InFile("Home", homePath, ""), InFile("Shared", sharedPath, "")},
		wantRows: []string{"Work", "Home"},
		paths:    []string{basePath},
	})
}

type aliasTarget struct {
	kind string
	tag  string
}

type zeroLockCase struct {
	rows     []Row
	wantRows []string
	paths    []string
}

func buildAliasPath(t *testing.T, target string, spec aliasTarget) string {
	t.Helper()
	dir := filepath.Dir(target)
	switch spec.kind {
	case "identical":
		return target
	case "dot":
		return buildLiteralDotPath(t, target, spec.tag)
	case "symlink":
		p := filepath.Join(dir, "sym-"+spec.tag+".notes")
		if err := os.Symlink(target, p); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		return p
	default:
		p := filepath.Join(dir, "hard-"+spec.tag+".notes")
		if err := os.Link(target, p); err != nil {
			t.Fatalf("hard link: %v", err)
		}
		return p
	}
}

func buildLiteralDotPath(t *testing.T, target, tag string) string {
	t.Helper()
	sep := string(os.PathSeparator)
	dot := "." + sep
	if tag == "shared" {
		dot = "." + sep + "." + sep
	}
	alias := filepath.Dir(target) + sep + dot + filepath.Base(target)
	if alias == target || !strings.Contains(alias, sep+"."+sep) {
		t.Fatalf("dot alias %q collapsed to %q", alias, target)
	}
	return alias
}

func assertZeroLockAliasFailure(t *testing.T, tc zeroLockCase) {
	t.Helper()
	var lockCalls atomic.Int32
	host, err := startHost(t.Context(), hostConfig{
		name:    "demo",
		timeout: context.WithTimeout,
		lockFn: func(file *os.File) error {
			lockCalls.Add(1)
			return fileowner.Lock(file)
		},
		newGate: newTurnGate,
		rows:    tc.rows,
	})
	if host != nil || !errors.Is(err, ErrFileConflict) {
		t.Fatalf("startHost alias = (%v, %v), want nil + %v", host, err, ErrFileConflict)
	}
	wantPrefix := fmt.Sprintf("instances %q and %q use the same journal file (", tc.wantRows[0], tc.wantRows[1])
	if !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("conflict error %q must start with %q", err.Error(), wantPrefix)
	}
	if got := lockCalls.Load(); got != 0 {
		t.Fatalf("lockFn called %d times on aliased batch, want 0", got)
	}
	for _, path := range tc.paths {
		assertFileBytes(t, path, []byte(seedJournal))
	}
}

// loom:tc LDT-065-REQ#TC-29a
func TestLocalBatchRollbackOnSecondLockFailure(t *testing.T) {
	unreadableErr := errors.New("unreadable lock state")
	tests := []struct {
		name       string
		secondErr  error
		holdExtern bool
	}{
		{name: "unsupported lock", secondErr: fileowner.ErrUnsupported},
		{name: "unreadable lock state", secondErr: unreadableErr},
		{name: "externally held", secondErr: fileowner.ErrHeld, holdExtern: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runBatchRollbackCase(t, tt.secondErr, tt.holdExtern)
		})
	}
}

type rollbackLockerConfig struct {
	failErr    error
	holdExtern bool
}

func runBatchRollbackCase(t *testing.T, wantErr error, holdExtern bool) {
	t.Helper()
	dir := t.TempDir()
	workPath, homePath := filepath.Join(dir, "work.notes"), filepath.Join(dir, "home.notes")
	writeSeedFile(t, workPath, seedJournal)
	writeSeedFile(t, homePath, seedJournal)
	host, err := startHost(t.Context(), hostConfig{
		name: "demo", timeout: context.WithTimeout, newGate: newTurnGate,
		lockFn: buildSecondFailureLocker(t, homePath, rollbackLockerConfig{failErr: wantErr, holdExtern: holdExtern}),
		rows:   []Row{InFile("Work", workPath, ""), InFile("Home", homePath, "")},
	})
	if host != nil || !errors.Is(err, ErrFileConflict) || !errors.Is(err, wantErr) {
		t.Fatalf("startHost = (%v, %v), want nil + %v and %v", host, err, ErrFileConflict, wantErr)
	}
	if !strings.Contains(err.Error(), "Home") {
		t.Fatalf("error %q must name Home", err.Error())
	}
	assertFileBytes(t, workPath, []byte(seedJournal))
	assertFileBytes(t, homePath, []byte(seedJournal))
	assertLockable(t, workPath)
}

func buildSecondFailureLocker(t *testing.T, homePath string, cfg rollbackLockerConfig) func(*os.File) error {
	t.Helper()
	if cfg.holdExtern {
		_ = openAndLockFile(t, homePath)
		return fileowner.Lock
	}
	var calls atomic.Int32
	return func(file *os.File) error {
		if calls.Add(1) == 1 {
			return fileowner.Lock(file)
		}
		return cfg.failErr
	}
}

// loom:tc LDT-065-REQ#TC-29a
func TestRestartAliasRefusedBeforeLockAndExternalConflictRefused(t *testing.T) {
	t.Run("live symlink alias rejected before lock call", func(t *testing.T) { testRestartAliasBeforeLock(t, "symlink") })
	t.Run("live hardlink alias rejected before lock call", func(t *testing.T) { testRestartAliasBeforeLock(t, "hardlink") })
	t.Run("external lock on distinct file rejected", testRestartExternalLock)
}

func testRestartAliasBeforeLock(t *testing.T, kind string) {
	dir := t.TempDir()
	workPath, homePath := filepath.Join(dir, "work.notes"), filepath.Join(dir, "home.notes")
	var lockCalls atomic.Int32
	host := startControlledHost(t, hostConfig{
		name:    "demo",
		timeout: context.WithTimeout,
		lockFn: func(file *os.File) error {
			lockCalls.Add(1)
			return fileowner.Lock(file)
		},
		newGate: newTurnGate,
		rows:    []Row{InFile("Work", workPath, ""), InFile("Home", homePath, "")},
	})
	assertRestartAliasSkipsLock(t, host, restartAliasTarget{
		workPath: workPath, homePath: homePath, kind: kind, lockCalls: &lockCalls,
	})
}

type restartAliasTarget struct {
	workPath  string
	homePath  string
	kind      string
	lockCalls *atomic.Int32
}

func assertRestartAliasSkipsLock(t *testing.T, host *Host, target restartAliasTarget) {
	t.Helper()
	if err := host.Stop(t.Context(), "Work"); err != nil {
		t.Fatalf("Stop Work: %v", err)
	}
	if err := os.Remove(target.workPath); err != nil {
		t.Fatalf("remove Work: %v", err)
	}
	linkRestartAlias(t, restartLinkSpec{target: target.homePath, dst: target.workPath, kind: target.kind})
	before := target.lockCalls.Load()
	err := host.Restart(t.Context(), "Work")
	wantPrefix := fmt.Sprintf("restart %q: file %q aliases live instance %q: ", "Work", target.workPath, "Home")
	if !errors.Is(err, ErrFileConflict) || !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("Restart alias err = %v, want ErrFileConflict starting with %q", err, wantPrefix)
	}
	if got := target.lockCalls.Load() - before; got != 0 {
		t.Fatalf("lockFn called %d times on aliased Restart, want 0", got)
	}
}

type restartLinkSpec struct {
	target string
	dst    string
	kind   string
}

func linkRestartAlias(t *testing.T, spec restartLinkSpec) {
	t.Helper()
	if spec.kind == "symlink" {
		if err := os.Symlink(spec.target, spec.dst); err != nil {
			t.Fatalf("symlink Work->Home: %v", err)
		}
		return
	}
	if err := os.Link(spec.target, spec.dst); err != nil {
		t.Fatalf("hardlink Work->Home: %v", err)
	}
}

func testRestartExternalLock(t *testing.T) {
	dir := t.TempDir()
	workPath, homePath := filepath.Join(dir, "work.notes"), filepath.Join(dir, "home.notes")
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: context.WithTimeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{InFile("Work", workPath, ""), InFile("Home", homePath, "")},
	})
	if err := host.Stop(t.Context(), "Work"); err != nil {
		t.Fatalf("Stop Work: %v", err)
	}
	writeSeedFile(t, workPath, seedJournal)
	_ = openAndLockFile(t, workPath)
	wantPrefix := fmt.Sprintf("restart %q (%q): ", "Work", workPath)
	if err := host.Restart(t.Context(), "Work"); !errors.Is(err, ErrFileConflict) || !errors.Is(err, fileowner.ErrHeld) || !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("Restart locked err = %v, want ErrFileConflict + ErrHeld starting with %q", err, wantPrefix)
	}
	assertFileBytes(t, workPath, []byte(seedJournal))
}

type gatedSink struct {
	file    *os.File
	writes  atomic.Int32
	stallAt int32
	entered chan struct{}
	release chan struct{}
}

func (s *gatedSink) Write(p []byte) (int, error) { return s.file.Write(p) }

func (s *gatedSink) Sync() error {
	if s.writes.Add(1) == s.stallAt {
		close(s.entered)
		<-s.release
	}
	return s.file.Sync()
}

type stalledSyncCheck struct {
	clock   *fakeClock
	entered chan struct{}
	release chan struct{}
}

// loom:tc LDT-065-REQ#TC-30
func TestBookChangesAndListUnblockedDuringStalledSync(t *testing.T) {
	svc, check := setupStalledSyncHost(t)
	wantSeed := notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: "NOTE-1", Text: "tea"}}
	if r := svc.Write(t.Context(), notes.Request{Number: "A", Text: "tea"}); r != wantSeed {
		t.Fatalf("seed write = %+v, want %+v", r, wantSeed)
	}
	assertDefensiveListCopy(t, svc)
	verifyStalledSyncReaders(t, svc, check)
}

func setupStalledSyncHost(t *testing.T) (notes.Notes, stalledSyncCheck) {
	t.Helper()
	check := stalledSyncCheck{clock: newFakeClock(), entered: make(chan struct{}), release: make(chan struct{})}
	row := inFile("Work", localRowOptions{
		path: filepath.Join(t.TempDir(), "work.notes"),
		wrapSink: func(file *os.File) syncWriter {
			return &gatedSink{file: file, stallAt: 2, entered: check.entered, release: check.release}
		},
		newStore: newPublishedStore,
		newGate:  newTurnGate,
	})
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: check.clock.timeout, lockFn: fileowner.Lock, newGate: newTurnGate, rows: []Row{row},
	})
	return Of(host, "Work"), check
}

func assertDefensiveListCopy(t *testing.T, svc notes.Notes) {
	t.Helper()
	wantNotes := []notes.Note{{ID: "NOTE-1", Text: "tea"}}
	got, err := svc.List(t.Context())
	if err != nil || got.At != 1 || !slices.Equal(got.Notes, wantNotes) {
		t.Fatalf("initial List = (%+v, %v), want %+v at 1", got, err, wantNotes)
	}
	got.Notes[0].Text = "corrupted"
	again, err := svc.List(t.Context())
	if err != nil || again.At != 1 || !slices.Equal(again.Notes, wantNotes) {
		t.Fatalf("List after caller mutation = (%+v, %v), want %+v at 1", again, err, wantNotes)
	}
}

type changesProbe struct {
	svc   notes.Notes
	clock *fakeClock
	after notes.Position
}

func verifyStalledSyncReaders(t *testing.T, svc notes.Notes, check stalledSyncCheck) {
	t.Helper()
	var wg sync.WaitGroup
	registerTeardown(t, &wg, check.clock)
	release := closeOnce(t, check.release)
	writeDone := startAsyncWrite(t.Context(), &wg, svc, notes.Request{Number: "B", Text: "milk"})
	awaitSignal(t, check.entered, "second sync did not stall")
	assertListAtOne(t, svc)
	probe := changesProbe{svc: svc, clock: check.clock, after: 1}
	assertStalledChangesResponses(t, &wg, probe)
	waitCommit := startWaitingChanges(t, &wg, probe)
	release()
	assertStalledWriteAndWaiter(t, writeDone, waitCommit)
}

func assertStalledChangesResponses(t *testing.T, wg *sync.WaitGroup, probe changesProbe) {
	t.Helper()
	assertChangesCancelDuringStall(t, wg, probe)
	assertChangesCallerDeadlineDuringStall(t, wg, probe)
	assertChangesTimeoutDuringStall(t, wg, probe)
}

func assertListAtOne(t *testing.T, svc notes.Notes) {
	t.Helper()
	list, err := svc.List(t.Context())
	if err != nil || list.At != 1 || !slices.Equal(list.Notes, []notes.Note{{ID: "NOTE-1", Text: "tea"}}) {
		t.Fatalf("List during stalled sync = %+v, %v", list, err)
	}
}

func assertChangesCancelDuringStall(t *testing.T, wg *sync.WaitGroup, probe changesProbe) {
	t.Helper()
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startAsyncChanges(cancelCtx, wg, probe.svc, 1)
	_ = nextWait(t, probe.clock, testWaitBudget)
	cancel()
	out := readChangesOutcome(t, done, "cancelled Changes blocked on stalled sync")
	if !errors.Is(out.err, context.Canceled) || len(out.changes) != 0 {
		t.Fatalf("cancelled Changes = (%+v, %v), want empty + %v", out.changes, out.err, context.Canceled)
	}
}

func assertChangesCallerDeadlineDuringStall(t *testing.T, wg *sync.WaitGroup, probe changesProbe) {
	t.Helper()
	caller := newControllableDeadline()
	defer caller.expire()
	done := startAsyncChanges(caller, wg, probe.svc, 1)
	_ = nextWait(t, probe.clock, testWaitBudget)
	caller.expire()
	out := readChangesOutcome(t, done, "caller-deadline Changes blocked on stalled sync")
	if !errors.Is(out.err, context.DeadlineExceeded) || len(out.changes) != 0 {
		t.Fatalf("caller-deadline Changes = (%+v, %v), want empty + %v", out.changes, out.err, context.DeadlineExceeded)
	}
}

func assertChangesTimeoutDuringStall(t *testing.T, wg *sync.WaitGroup, probe changesProbe) {
	t.Helper()
	done := startAsyncChanges(t.Context(), wg, probe.svc, 1)
	nextWait(t, probe.clock, testWaitBudget).expire()
	out := readChangesOutcome(t, done, "expired Changes blocked on stalled sync")
	if out.err != nil || len(out.changes) != 0 {
		t.Fatalf("expired Changes = (%+v, %v), want empty + nil", out.changes, out.err)
	}
}

func startWaitingChanges(t *testing.T, wg *sync.WaitGroup, probe changesProbe) <-chan changesOutcome {
	t.Helper()
	done := startAsyncChanges(t.Context(), wg, probe.svc, probe.after)
	_ = nextWait(t, probe.clock, testWaitBudget)
	return done
}

func assertStalledWriteAndWaiter(t *testing.T, writeDone <-chan writeOutcome, waitCommit <-chan changesOutcome) {
	t.Helper()
	res := readWriteOutcome(t, writeDone, "stalled write did not complete after release")
	wantNote := notes.Note{ID: "NOTE-2", Text: "milk"}
	if res != (notes.Result{Outcome: notes.Accepted, Note: wantNote}) {
		t.Fatalf("second write = %+v, want accepted %+v", res, wantNote)
	}
	out := readChangesOutcome(t, waitCommit, "waiting Changes did not wake after sync release")
	wantChanges := []notes.Change{{At: 2, Note: wantNote}}
	if out.err != nil || !slices.Equal(out.changes, wantChanges) {
		t.Fatalf("Changes after commit = (%+v, %v), want %+v", out.changes, out.err, wantChanges)
	}
}

type failingSink struct {
	file          *os.File
	writes        atomic.Int32
	failAt        int32
	partialAppend bool
	failErr       error
}

func (s *failingSink) Write(p []byte) (int, error) {
	if s.writes.Add(1) == s.failAt && s.partialAppend {
		half := len(p) / 2
		n, _ := s.file.Write(p[:half])
		return n, s.failErr
	}
	return s.file.Write(p)
}

func (s *failingSink) Sync() error {
	if s.writes.Load() == s.failAt && !s.partialAppend {
		return s.failErr
	}
	return s.file.Sync()
}

// loom:tc LDT-065-REQ#TC-30b
func TestJournalPoisonOnPartialAppendAndSyncFailure(t *testing.T) {
	t.Run("partial append failure", func(t *testing.T) {
		runPoisonCase(t, true, notes.List{Notes: []notes.Note{{ID: "NOTE-1", Text: "tea"}}, At: 1})
	})
	t.Run("sync failure after complete line", func(t *testing.T) {
		runPoisonCase(t, false, notes.List{Notes: []notes.Note{{ID: "NOTE-1", Text: "tea"}, {ID: "NOTE-2", Text: "milk"}}, At: 2})
	})
}

func runPoisonCase(t *testing.T, partialAppend bool, wantReopen notes.List) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "work.notes")
	fault := errors.New("disk fault")
	row := inFile("Work", localRowOptions{
		path: path,
		wrapSink: func(file *os.File) syncWriter {
			return &failingSink{file: file, failAt: 2, partialAppend: partialAppend, failErr: fault}
		},
		newStore: newPublishedStore,
		newGate:  newTurnGate,
	})
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: context.WithTimeout, lockFn: fileowner.Lock, newGate: newTurnGate, rows: []Row{row},
	})
	assertPoisonSeedAndFault(t, poisonCheck{host: host, path: path, fault: fault, wantReopen: wantReopen})
}

type poisonCheck struct {
	host       *Host
	path       string
	fault      error
	wantReopen notes.List
}

func assertPoisonSeedAndFault(t *testing.T, tc poisonCheck) {
	t.Helper()
	wantSeed := notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: "NOTE-1", Text: "tea"}}
	if r := Of(tc.host, "Work").Write(t.Context(), notes.Request{Number: "A", Text: "tea"}); r != wantSeed {
		t.Fatalf("seed A = %+v, want %+v", r, wantSeed)
	}
	assertPoisonedWriteSequence(t, tc)
	if err := tc.host.Close(context.Background()); err != nil {
		t.Fatalf("close poisoned host: %v", err)
	}
	assertReopenAndReplayB(t, tc.path, tc.wantReopen)
}

func assertPoisonedWriteSequence(t *testing.T, tc poisonCheck) {
	t.Helper()
	svc := Of(tc.host, "Work")
	wantUnknown := notes.Result{Outcome: notes.Unknown, Reason: tc.fault.Error()}
	if r := svc.Write(t.Context(), notes.Request{Number: "B", Text: "milk"}); r != wantUnknown {
		t.Fatalf("failed write B = %+v, want %+v", r, wantUnknown)
	}
	if view := Health(tc.host, "Work"); view.State != observe.Failed || !strings.Contains(view.Reason, tc.fault.Error()) {
		t.Fatalf("Work health after fault = %+v, want failed with %q", view, tc.fault.Error())
	}
	bytesAfterB := readAllBytes(t, tc.path)
	wantRefused := notes.Result{Outcome: notes.Refused, Reason: tc.fault.Error()}
	if r := svc.Write(t.Context(), notes.Request{Number: "C", Text: "oat"}); r != wantRefused {
		t.Fatalf("write C after poison = %+v, want %+v", r, wantRefused)
	}
	assertFileBytes(t, tc.path, bytesAfterB)
	assertListAtOne(t, svc)
}

func assertReopenAndReplayB(t *testing.T, path string, wantReopen notes.List) {
	t.Helper()
	reopened, err := Start(t.Context(), "reopen", nil, InFile("Work", path, ""))
	if err != nil {
		t.Fatalf("reopen Start: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	svc := Of(reopened, "Work")
	if list, listErr := svc.List(t.Context()); listErr != nil || list.At != wantReopen.At || !slices.Equal(list.Notes, wantReopen.Notes) {
		t.Fatalf("reopened List = (%+v, %v); want %+v", list, listErr, wantReopen)
	}
	assertReplayBAndFinalList(t, svc)
}

func assertReplayBAndFinalList(t *testing.T, svc notes.Notes) {
	t.Helper()
	wantNote := notes.Note{ID: "NOTE-2", Text: "milk"}
	if res := svc.Write(t.Context(), notes.Request{Number: "B", Text: "milk"}); res != (notes.Result{Outcome: notes.Accepted, Note: wantNote}) {
		t.Fatalf("replay B = %+v, want accepted %+v", res, wantNote)
	}
	wantNotes := []notes.Note{{ID: "NOTE-1", Text: "tea"}, wantNote}
	if final, err := svc.List(t.Context()); err != nil || final.At != 2 || !slices.Equal(final.Notes, wantNotes) {
		t.Fatalf("final List = %+v, %v; want %+v at 2", final, err, wantNotes)
	}
}

// loom:tc LDT-065-REQ#TC-30
func TestWaitingChangesWokenByWriteAndEmptyExpiry(t *testing.T) {
	t.Run("in this process", testWaitingChangesInProcess)
	t.Run("from a server", testWaitingChangesRemote)
}

func testWaitingChangesInProcess(t *testing.T) {
	clock := newFakeClock()
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: clock.timeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{InFile("Work", filepath.Join(t.TempDir(), "work.notes"), "")},
	})
	svc := Of(host, "Work")
	assertWaitingWakeAndEmptyExpiry(t, wakeAndEmptyTarget{waiter: svc, writer: svc, clock: clock})
}

func testWaitingChangesRemote(t *testing.T) {
	fix := startRemoteFixture(t)
	assertWaitingWakeAndEmptyExpiry(t, wakeAndEmptyTarget{waiter: fix.clientSvc, writer: fix.serverSvc, clock: fix.serverClock})
}

type wakeAndEmptyTarget struct {
	waiter notes.Notes
	writer notes.Notes
	clock  *fakeClock
}

func assertWaitingWakeAndEmptyExpiry(t *testing.T, target wakeAndEmptyTarget) {
	t.Helper()
	var wg sync.WaitGroup
	registerTeardown(t, &wg, target.clock)
	done := startAsyncChanges(t.Context(), &wg, target.waiter, 0)
	_ = nextWait(t, target.clock, testWaitBudget)
	wantNote := notes.Note{ID: "NOTE-1", Text: "news"}
	wantRes := notes.Result{Outcome: notes.Accepted, Note: wantNote}
	if res := target.writer.Write(t.Context(), notes.Request{Number: "A", Text: "news"}); res != wantRes {
		t.Fatalf("write news = %+v, want %+v", res, wantRes)
	}
	assertWakeDelivered(t, done, wantNote)
	assertPositiveEmptyWait(t, &wg, target)
}

func assertWakeDelivered(t *testing.T, done <-chan changesOutcome, note notes.Note) {
	t.Helper()
	out := readChangesOutcome(t, done, "waiting Changes did not wake on write")
	want := []notes.Change{{At: 1, Note: note}}
	if out.err != nil || !slices.Equal(out.changes, want) {
		t.Fatalf("woken Changes = (%+v, %v), want %+v", out.changes, out.err, want)
	}
}

func assertPositiveEmptyWait(t *testing.T, wg *sync.WaitGroup, target wakeAndEmptyTarget) {
	t.Helper()
	done := startAsyncChanges(t.Context(), wg, target.waiter, 1)
	nextWait(t, target.clock, testWaitBudget).expire()
	out := readChangesOutcome(t, done, "positive empty Changes wait did not return")
	if out.err != nil || len(out.changes) != 0 {
		t.Fatalf("positive empty Changes = (%+v, %v), want empty + nil", out.changes, out.err)
	}
}

func TestStopInterruptsWaitingChanges(t *testing.T) {
	t.Run("in this process", testStopInterruptsInProcessChanges)
	t.Run("from a server", testStopInterruptsRemoteChanges)
}

func testStopInterruptsInProcessChanges(t *testing.T) {
	clock := newFakeClock()
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: clock.timeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{InFile("Work", filepath.Join(t.TempDir(), "work.notes"), "")},
	})
	var wg sync.WaitGroup
	registerTeardown(t, &wg, clock)
	done := startAsyncChanges(t.Context(), &wg, Of(host, "Work"), 0)
	_ = nextWait(t, clock, testWaitBudget)
	if err := host.Stop(t.Context(), "Work"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	out := readChangesOutcome(t, done, "waiting in-process Changes did not exit on Stop")
	if !errors.Is(out.err, context.Canceled) || errors.Is(out.err, notes.ErrStopped) || len(out.changes) != 0 {
		t.Fatalf("in-process Stop Changes = (%+v, %v), want empty + %v (not ErrStopped)", out.changes, out.err, context.Canceled)
	}
}

func testStopInterruptsRemoteChanges(t *testing.T) {
	fix := startRemoteFixture(t)
	var wg sync.WaitGroup
	registerTeardown(t, &wg, fix.serverClock)
	done := startAsyncChanges(t.Context(), &wg, fix.clientSvc, 0)
	_ = nextWait(t, fix.serverClock, testWaitBudget)
	if err := fix.clientHost.Stop(t.Context(), "Shared"); err != nil {
		t.Fatalf("Stop Shared: %v", err)
	}
	out := readChangesOutcome(t, done, "waiting remote Changes did not exit on Stop")
	if !errors.Is(out.err, notes.ErrUnreachable) || !errors.Is(out.err, context.Canceled) || errors.Is(out.err, notes.ErrStopped) || len(out.changes) != 0 {
		t.Fatalf("remote Stop Changes = (%+v, %v), want empty + ErrUnreachable+Canceled (not ErrStopped)", out.changes, out.err)
	}
	if list, err := fix.serverSvc.List(t.Context()); err != nil || list.At != 0 || len(list.Notes) != 0 {
		t.Fatalf("server list after client Stop = (%+v, %v), want empty at 0", list, err)
	}
}

type remoteFixture struct {
	serverHost  *Host
	clientHost  *Host
	serverClock *fakeClock
	serverSvc   notes.Notes
	clientSvc   notes.Notes
}

func startRemoteFixture(t *testing.T) remoteFixture {
	t.Helper()
	serverClock := newFakeClock()
	serverHost := startControlledHost(t, hostConfig{
		name: "server", timeout: serverClock.timeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{InFile("Server", filepath.Join(t.TempDir(), "server.notes"), "")},
	})
	srv := httptest.NewServer(Handler(Of(serverHost, "Server")))
	t.Cleanup(srv.Close)
	t.Cleanup(serverClock.expireAll)
	clientHost := startControlledHost(t, hostConfig{
		name: "client", timeout: context.WithTimeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{FromServer("Shared", srv.URL, "", testPollEvery)},
	})
	return remoteFixture{
		serverHost: serverHost, clientHost: clientHost, serverClock: serverClock,
		serverSvc: Of(serverHost, "Server"), clientSvc: Of(clientHost, "Shared"),
	}
}

type gateCallerKey struct{}

func withGateCaller(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, gateCallerKey{}, name)
}

func gateCaller(ctx context.Context) string {
	name, _ := ctx.Value(gateCallerKey{}).(string)
	return name
}

type doneWatchContext struct {
	deadline func() (time.Time, bool)
	done     func() <-chan struct{}
	err      func() error
	value    func(any) any
	onDone   func()
}

func (c doneWatchContext) Deadline() (time.Time, bool) { return c.deadline() }
func (c doneWatchContext) Err() error                  { return c.err() }
func (c doneWatchContext) Value(key any) any           { return c.value(key) }

func (c doneWatchContext) Done() <-chan struct{} {
	c.onDone()
	return c.done()
}

type gateObserver struct {
	inner    turnGate
	mu       sync.Mutex
	held     bool
	acquired chan string
	entered  chan string
	waiting  chan string
}

func newGateObserver() *gateObserver {
	return &gateObserver{
		inner:    newTurnGate(),
		acquired: make(chan string, testClockBuf),
		entered:  make(chan string, testClockBuf),
		waiting:  make(chan string, testClockBuf),
	}
}

func (g *gateObserver) Acquire(ctx context.Context) error {
	name := gateCaller(ctx)
	callCtx := g.wrapWaitContext(ctx, name)
	if err := g.inner.Acquire(callCtx); err != nil {
		return err
	}
	g.mu.Lock()
	g.held = true
	notifyTag(g.acquired, name)
	g.mu.Unlock()
	return nil
}

func (g *gateObserver) wrapWaitContext(ctx context.Context, name string) context.Context {
	g.mu.Lock()
	held := g.held
	g.mu.Unlock()
	if !held || name == "" {
		return ctx
	}
	notifyTag(g.entered, name)
	var once sync.Once
	return doneWatchContext{
		deadline: ctx.Deadline,
		done:     ctx.Done,
		err:      ctx.Err,
		value:    ctx.Value,
		onDone:   func() { once.Do(func() { notifyTag(g.waiting, name) }) },
	}
}

func (g *gateObserver) Release() {
	g.mu.Lock()
	g.held = false
	g.mu.Unlock()
	g.inner.Release()
}

func notifyTag(ch chan<- string, name string) {
	if name == "" {
		return
	}
	select {
	case ch <- name:
	default:
	}
}

type tagWait struct {
	ch    <-chan string
	want  string
	limit time.Duration
	msg   string
}

func awaitTag(t *testing.T, wait tagWait) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), wait.limit)
	defer cancel()
	select {
	case got := <-wait.ch:
		if got != wait.want {
			t.Fatalf("%s: observed caller %q, want %q", wait.msg, got, wait.want)
		}
	case <-waitCtx.Done():
		t.Fatalf("%s: timed out waiting for %q", wait.msg, wait.want)
	}
}

func newContenderCtx(t *testing.T, cancelMode bool, tag string) (context.Context, func(), error) {
	t.Helper()
	if cancelMode {
		ctx, cancel := context.WithCancel(t.Context())
		return withGateCaller(ctx, tag), cancel, context.Canceled
	}
	caller := newControllableDeadline()
	return withGateCaller(caller, tag), caller.expire, context.DeadlineExceeded
}

func awaitGateContender(t *testing.T, gate *gateObserver, tag string) {
	t.Helper()
	awaitTag(t, tagWait{ch: gate.entered, want: tag, limit: testDeadline, msg: tag + " did not reach held gate"})
	awaitTag(t, tagWait{ch: gate.waiting, want: tag, limit: testContentionWait, msg: tag + " did not watch ctx.Done() in gate wait"})
}

type writerContendCase struct {
	number     string
	text       string
	cancelMode bool
}

type slotContendCase struct {
	op         string
	cancelMode bool
}

// loom:tc LDT-065-REQ#TC-30
func TestContendingWriteAndLifecycleHonorCancellation(t *testing.T) {
	t.Run("contending writer honors cancel during stalled sync", func(t *testing.T) {
		runWriterContentionCase(t, writerContendCase{number: "C", text: "oat", cancelMode: true})
	})
	t.Run("contending writer honors deadline during stalled sync", func(t *testing.T) {
		runWriterContentionCase(t, writerContendCase{number: "D", text: "rye", cancelMode: false})
	})
	t.Run("contending Restart honors cancel while owner holds slot", func(t *testing.T) {
		runSlotContentionCase(t, slotContendCase{op: "Restart", cancelMode: true})
	})
	t.Run("contending Restart honors deadline while owner holds slot", func(t *testing.T) {
		runSlotContentionCase(t, slotContendCase{op: "Restart", cancelMode: false})
	})
	t.Run("contending Stop honors cancel while owner holds slot", func(t *testing.T) {
		runSlotContentionCase(t, slotContendCase{op: "Stop", cancelMode: true})
	})
	t.Run("contending Stop honors deadline while owner holds slot", func(t *testing.T) {
		runSlotContentionCase(t, slotContendCase{op: "Stop", cancelMode: false})
	})
}

type writerContenderTarget struct {
	svc  notes.Notes
	gate *gateObserver
	spec writerContendCase
}

func runWriterContentionCase(t *testing.T, spec writerContendCase) {
	t.Helper()
	target := setupGatedWriterContention(t)
	var wg sync.WaitGroup
	registerTeardown(t, &wg, target.check.clock)
	release := closeOnce(t, target.check.release)
	write1 := startAsyncWrite(withGateCaller(t.Context(), "owner-write"), &wg, target.svc, notes.Request{Number: "B", Text: "milk"})
	awaitTag(t, tagWait{ch: target.gate.acquired, want: "owner-write", limit: testDeadline, msg: "owner write did not acquire gate"})
	awaitSignal(t, target.check.entered, "owner write did not enter stalled sync")
	assertOneWriterContender(t, &wg, writerContenderTarget{svc: target.svc, gate: target.gate, spec: spec})
	assertListAtOne(t, target.svc)
	release()
	assertOwnerAndFollowupWrites(t, target.svc, write1)
}

type gatedWriterFixture struct {
	svc   notes.Notes
	gate  *gateObserver
	check stalledSyncCheck
}

func setupGatedWriterContention(t *testing.T) gatedWriterFixture {
	t.Helper()
	gate := newGateObserver()
	check := stalledSyncCheck{clock: newFakeClock(), entered: make(chan struct{}), release: make(chan struct{})}
	return gatedWriterFixture{svc: startGatedWriterHost(t, gate, check), gate: gate, check: check}
}

func startGatedWriterHost(t *testing.T, gate *gateObserver, check stalledSyncCheck) notes.Notes {
	t.Helper()
	row := inFile("Work", localRowOptions{
		path: filepath.Join(t.TempDir(), "work.notes"),
		wrapSink: func(file *os.File) syncWriter {
			return &gatedSink{file: file, stallAt: 2, entered: check.entered, release: check.release}
		},
		newStore: newPublishedStore,
		newGate:  func() turnGate { return gate },
	})
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: check.clock.timeout, lockFn: fileowner.Lock, newGate: newTurnGate, rows: []Row{row},
	})
	svc := Of(host, "Work")
	wantSeed := notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: "NOTE-1", Text: "tea"}}
	if r := svc.Write(t.Context(), notes.Request{Number: "A", Text: "tea"}); r != wantSeed {
		t.Fatalf("seed write = %+v, want %+v", r, wantSeed)
	}
	return svc
}

func assertOneWriterContender(t *testing.T, wg *sync.WaitGroup, target writerContenderTarget) {
	t.Helper()
	ctx, endCaller, wantErr := newContenderCtx(t, target.spec.cancelMode, "contend-write-"+target.spec.number)
	defer endCaller()
	done := startAsyncWrite(ctx, wg, target.svc, notes.Request{Number: target.spec.number, Text: target.spec.text})
	awaitGateContender(t, target.gate, "contend-write-"+target.spec.number)
	endCaller()
	want := notes.Result{Outcome: notes.Refused, Reason: wantErr.Error()}
	if r := readWriteWithin(t, done, waitSpec{limit: testContentionWait, msg: "ended contending writer blocked"}); r != want {
		t.Fatalf("contending writer = %+v, want %+v", r, want)
	}
}

func assertOwnerAndFollowupWrites(t *testing.T, svc notes.Notes, write1 <-chan writeOutcome) {
	t.Helper()
	want2 := notes.Note{ID: "NOTE-2", Text: "milk"}
	if r := readWriteOutcome(t, write1, "owner write did not finish after release"); r != (notes.Result{Outcome: notes.Accepted, Note: want2}) {
		t.Fatalf("owner write = %+v, want accepted %+v", r, want2)
	}
	want3 := notes.Note{ID: "NOTE-3", Text: "fig"}
	if r := svc.Write(t.Context(), notes.Request{Number: "E", Text: "fig"}); r != (notes.Result{Outcome: notes.Accepted, Note: want3}) {
		t.Fatalf("followup write = %+v, want accepted %+v", r, want3)
	}
	wantNotes := []notes.Note{{ID: "NOTE-1", Text: "tea"}, want2, want3}
	if list, err := svc.List(t.Context()); err != nil || list.At != 3 || !slices.Equal(list.Notes, wantNotes) {
		t.Fatalf("final list = (%+v, %v), want %+v at 3", list, err, wantNotes)
	}
}

type slotContenderTarget struct {
	tc   closeOverrunCase
	gate *gateObserver
	spec slotContendCase
}

type slotContention struct {
	tc        closeOverrunCase
	heldDone  <-chan errOutcome
	ownerStop <-chan errOutcome
}

func runSlotContentionCase(t *testing.T, spec slotContendCase) {
	t.Helper()
	gate := newGateObserver()
	tc := setupSlotContentionCase(t, gate)
	var wg sync.WaitGroup
	registerTeardown(t, &wg, tc.clock)
	tc.releaseFn = closeOnce(t, tc.release)
	exerciseSlotContention(t, &wg, slotContenderTarget{tc: tc, gate: gate, spec: spec})
}

func exerciseSlotContention(t *testing.T, wg *sync.WaitGroup, target slotContenderTarget) {
	t.Helper()
	ownerCtx, cancelOwner := context.WithCancel(t.Context())
	t.Cleanup(cancelOwner)
	heldDone := startHeldCall(wg, Of(target.tc.host, "Work"))
	awaitSignal(t, target.tc.entered, "held call did not enter")
	ownerStop := startStopCall(withGateCaller(ownerCtx, "owner-stop"), wg, target.tc.host, "Work")
	awaitTag(t, tagWait{ch: target.gate.acquired, want: "owner-stop", limit: testDeadline, msg: "owner Stop did not acquire slot gate"})
	assertOneSlotContender(t, wg, target)
	finishSlotContention(t, cancelOwner, slotContention{tc: target.tc, heldDone: heldDone, ownerStop: ownerStop})
}

func finishSlotContention(t *testing.T, cancelOwner context.CancelFunc, sc slotContention) {
	t.Helper()
	if got := sc.tc.stops.Load(); got != 0 {
		t.Fatalf("Shutdown ran %d times while held call active", got)
	}
	cancelOwner()
	assertOwnerOverrunThenCleanSettle(t, sc)
}

func setupSlotContentionCase(t *testing.T, gate *gateObserver) closeOverrunCase {
	t.Helper()
	clock := newFakeClock()
	provider := &heldProvider{
		entered: make(chan struct{}), release: make(chan struct{}), stops: &atomic.Int32{},
	}
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: clock.timeout, lockFn: fileowner.Lock,
		newGate: func() turnGate { return gate },
		rows:    []Row{heldRow("Work", provider)},
	})
	return closeOverrunCase{
		host: host, clock: clock, stops: provider.stops, entered: provider.entered, release: provider.release,
	}
}

func assertOneSlotContender(t *testing.T, wg *sync.WaitGroup, target slotContenderTarget) {
	t.Helper()
	ctx, endCaller, wantErr := newContenderCtx(t, target.spec.cancelMode, "contend-"+target.spec.op)
	defer endCaller()
	done := startSlotOp(ctx, wg, target.tc.host, target.spec.op)
	awaitGateContender(t, target.gate, "contend-"+target.spec.op)
	endCaller()
	if err := readErrWithin(t, done, waitSpec{limit: testContentionWait, msg: "ended contending " + target.spec.op + " blocked"}); !errors.Is(err, wantErr) {
		t.Fatalf("contending %s = %v, want %v", target.spec.op, err, wantErr)
	}
}

func startSlotOp(ctx context.Context, wg *sync.WaitGroup, host *Host, op string) <-chan errOutcome {
	if op == "Restart" {
		return startRestartCall(ctx, wg, host, "Work")
	}
	return startStopCall(ctx, wg, host, "Work")
}

func assertOwnerOverrunThenCleanSettle(t *testing.T, sc slotContention) {
	t.Helper()
	if err := readErrOutcome(t, sc.ownerStop, "owner Stop did not return after cancel"); !errors.Is(err, inject.ErrNotStopped) {
		t.Fatalf("owner Stop = %v, want %v", err, inject.ErrNotStopped)
	}
	if got := sc.tc.stops.Load(); got != 0 {
		t.Fatalf("Shutdown ran %d times before held call released", got)
	}
	sc.tc.releaseFn()
	if err := readErrOutcome(t, sc.heldDone, "held call did not return"); err != nil {
		t.Fatalf("held call = %v, want nil", err)
	}
	if err := sc.tc.host.Stop(t.Context(), "Work"); err != nil {
		t.Fatalf("settled Stop = %v, want nil", err)
	}
	if got := sc.tc.stops.Load(); got != 1 {
		t.Fatalf("Shutdown count = %d, want 1", got)
	}
}

// loom:tc LDT-065-REQ#TC-30
func TestBookChangesUsesOneDerivedContextAcrossWake(t *testing.T) {
	t.Run("expires empty on single budget after observed wakes", testSingleBudgetExpiresAfterWakes)
	t.Run("delivers committed change after observed spurious wake", testSingleBudgetDeliversAfterWake)
}

type observedStore struct {
	inner   *publishedBook
	entered atomic.Int32
	reads   atomic.Int32
	allowed atomic.Int32
	notify  chan struct{}
}

func newObservedStore() *observedStore {
	p := &publishedBook{}
	p.init(nil)
	s := &observedStore{inner: p, notify: make(chan struct{}, 1)}
	s.allowed.Store(1)
	return s
}

func (o *observedStore) init(entries []entry) { o.inner.init(entries) }
func (o *observedStore) snapshot() notes.List { return o.inner.snapshot() }
func (o *observedStore) publish(e entry)      { o.inner.publish(e) }
func (o *observedStore) planWrite(r notes.Request) (notes.Note, notes.Result, bool) {
	return o.inner.planWrite(r)
}

func (o *observedStore) since(after notes.Position) ([]notes.Change, <-chan struct{}, error) {
	n := o.entered.Add(1)
	if n > o.allowed.Load() {
		o.reads.Add(1)
		notifySignal(o.notify)
		return nil, nil, errUnexpectedReread
	}
	changes, ch, err := o.inner.since(after)
	o.reads.Add(1)
	notifySignal(o.notify)
	return changes, ch, err
}

func notifySignal(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

type observedBook struct {
	book         *book
	store        *observedStore
	clock        *fakeClock
	timeoutCalls *atomic.Int32
}

func newObservedBook() observedBook {
	clock := newFakeClock()
	calls := &atomic.Int32{}
	store := newObservedStore()
	b := &book{
		store: store,
		timeout: func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
			calls.Add(1)
			return clock.timeout(parent, d)
		},
	}
	return observedBook{book: b, store: store, clock: clock, timeoutCalls: calls}
}

func testSingleBudgetExpiresAfterWakes(t *testing.T) {
	synctest.Test(t, runSingleBudgetExpiresAfterWakes)
}

func runSingleBudgetExpiresAfterWakes(t *testing.T) {
	obs := newObservedBook()
	var wg sync.WaitGroup
	registerTeardown(t, &wg, obs.clock)
	done := startAsyncChanges(t.Context(), &wg, obs.book, 0)
	wait := awaitInitialBookWait(t, obs)
	for want := int32(testExpectedReads); want <= testSpuriousWakeLast; want++ {
		assertObservedSpuriousWake(t, obs, want)
	}
	wait.expire()
	out := readChangesOutcome(t, done, "Changes did not return after single derived wait expired")
	if out.err != nil || len(out.changes) != 0 || obs.timeoutCalls.Load() != 1 || obs.store.reads.Load() != testSpuriousWakeLast {
		t.Fatalf("Changes=(%+v, %v) timeoutCalls=%d reads=%d; want empty, nil, 1, %d",
			out.changes, out.err, obs.timeoutCalls.Load(), obs.store.reads.Load(), testSpuriousWakeLast)
	}
}

func testSingleBudgetDeliversAfterWake(t *testing.T) {
	synctest.Test(t, runSingleBudgetDeliversAfterWake)
}

func runSingleBudgetDeliversAfterWake(t *testing.T) {
	obs := newObservedBook()
	var wg sync.WaitGroup
	registerTeardown(t, &wg, obs.clock)
	done := startAsyncChanges(t.Context(), &wg, obs.book, 0)
	_ = awaitInitialBookWait(t, obs)
	assertObservedSpuriousWake(t, obs, testExpectedReads)
	assertCommittedDeliveryAfterWake(t, obs, done)
}

func assertCommittedDeliveryAfterWake(t *testing.T, obs observedBook, done <-chan changesOutcome) {
	t.Helper()
	obs.store.allowed.Store(testExpectedReads + 1)
	wantNote := notes.Note{ID: "NOTE-1", Text: "tea"}
	obs.store.publish(entry{Request: notes.Request{Number: "A", Text: "tea"}, Note: wantNote})
	out := readChangesOutcome(t, done, "Changes did not wake for committed entry after spurious wake")
	wantChanges := []notes.Change{{At: 1, Note: wantNote}}
	if out.err != nil || !slices.Equal(out.changes, wantChanges) || obs.timeoutCalls.Load() != 1 || obs.store.reads.Load() != testExpectedReads+1 {
		t.Fatalf("Changes=(%+v, %v) timeoutCalls=%d reads=%d; want %+v, nil, 1, 3",
			out.changes, out.err, obs.timeoutCalls.Load(), obs.store.reads.Load(), wantChanges)
	}
}

func awaitInitialBookWait(t *testing.T, obs observedBook) waitHandle {
	t.Helper()
	awaitReadsAtLeast(t, obs.store, 1)
	wait := nextWait(t, obs.clock, testWaitBudget)
	synctest.Wait()
	if got := obs.timeoutCalls.Load(); got != 1 {
		t.Fatalf("timeout calls at initial wait = %d, want 1", got)
	}
	return wait
}

func assertObservedSpuriousWake(t *testing.T, obs observedBook, wantRead int32) {
	t.Helper()
	obs.store.allowed.Store(wantRead)
	pulseStoreWake(obs.store.inner)
	awaitReadsAtLeast(t, obs.store, wantRead)
	synctest.Wait()
	if got := obs.store.reads.Load(); got != wantRead {
		t.Fatalf("observed reread count = %d, want %d", got, wantRead)
	}
	if got := obs.timeoutCalls.Load(); got != 1 {
		t.Fatalf("timeout calls after wake %d = %d, want 1", wantRead, got)
	}
	if queued := len(obs.clock.waits); queued != 0 {
		t.Fatalf("unexpected extra timeout registrations queued after wake: %d", queued)
	}
}

func awaitReadsAtLeast(t *testing.T, store *observedStore, want int32) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testDeadline)
	defer cancel()
	for store.reads.Load() < want {
		select {
		case <-store.notify:
		case <-waitCtx.Done():
			t.Fatalf("timed out waiting for reread count %d (at %d)", want, store.reads.Load())
		}
	}
}

func pulseStoreWake(p *publishedBook) {
	p.mu.Lock()
	close(p.changed)
	p.changed = make(chan struct{})
	p.mu.Unlock()
}

type priorityStore struct {
	inner  *publishedBook
	reads  atomic.Int32
	onRead func(int32)
}

func newPriorityStore(onRead func(int32)) *priorityStore {
	p := &publishedBook{}
	p.init(nil)
	return &priorityStore{inner: p, onRead: onRead}
}

func (s *priorityStore) init(entries []entry) { s.inner.init(entries) }
func (s *priorityStore) snapshot() notes.List { return s.inner.snapshot() }
func (s *priorityStore) publish(e entry)      { s.inner.publish(e) }
func (s *priorityStore) planWrite(r notes.Request) (notes.Note, notes.Result, bool) {
	return s.inner.planWrite(r)
}

func (s *priorityStore) since(after notes.Position) ([]notes.Change, <-chan struct{}, error) {
	n := s.reads.Add(1)
	if s.onRead != nil {
		s.onRead(n)
	}
	return s.inner.since(after)
}

// loom:tc LDT-065-REQ#TC-30
func TestBookChangesCallerPriorityWins(t *testing.T) {
	t.Run("entry canceled or expired wins over committed changes", testPriorityEntry)
	t.Run("cancel or deadline during initial read wins over returned changes", testPriorityDuringInitialRead)
	t.Run("both caller done and commit wake ready simultaneously", testPriorityBothReadyAtSelect)
	t.Run("cancel or deadline during wake reread wins over committed changes", testPriorityDuringWakeReread)
	t.Run("List honors canceled or expired caller context", testListCallerPriority)
}

func testPriorityEntry(t *testing.T) {
	store := newPriorityStore(nil)
	store.publish(entry{Request: notes.Request{Number: "A", Text: "tea"}, Note: notes.Note{ID: "NOTE-1", Text: "tea"}})
	b := &book{store: store, timeout: context.WithTimeout}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if ch, err := b.Changes(canceled, 0, testWaitBudget); !errors.Is(err, context.Canceled) || len(ch) != 0 {
		t.Fatalf("entry canceled Changes = (%+v, %v), want empty + %v", ch, err, context.Canceled)
	}
	expired := newControllableDeadline()
	expired.expire()
	if ch, err := b.Changes(expired, 0, testWaitBudget); !errors.Is(err, context.DeadlineExceeded) || len(ch) != 0 {
		t.Fatalf("entry expired Changes = (%+v, %v), want empty + %v", ch, err, context.DeadlineExceeded)
	}
	if got := store.reads.Load(); got != 0 {
		t.Fatalf("entry canceled/expired Changes read store %d times, want 0", got)
	}
}

func testPriorityDuringInitialRead(t *testing.T) {
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	assertInitialReadPriority(cancelCtx, t, cancel, context.Canceled)
	expired := newControllableDeadline()
	defer expired.expire()
	assertInitialReadPriority(expired, t, expired.expire, context.DeadlineExceeded)
}

func assertInitialReadPriority(callerCtx context.Context, t *testing.T, endCaller func(), wantErr error) {
	t.Helper()
	store := newPriorityStore(func(n int32) {
		if n == 1 {
			endCaller()
		}
	})
	store.publish(entry{Request: notes.Request{Number: "A", Text: "tea"}, Note: notes.Note{ID: "NOTE-1", Text: "tea"}})
	b := &book{store: store, timeout: context.WithTimeout}
	if ch, err := b.Changes(callerCtx, 0, 0); !errors.Is(err, wantErr) || len(ch) != 0 {
		t.Fatalf("initial-read Changes = (%+v, %v), want empty + %v", ch, err, wantErr)
	}
}

func testPriorityBothReadyAtSelect(t *testing.T) {
	for range testPriorityTrials {
		cancelCtx, cancel := context.WithCancel(t.Context())
		assertBothReadySelectOutcome(cancelCtx, t, cancel, context.Canceled)
		expired := newControllableDeadline()
		assertBothReadySelectOutcome(expired, t, expired.expire, context.DeadlineExceeded)
	}
}

func assertBothReadySelectOutcome(callerCtx context.Context, t *testing.T, endCaller func(), wantErr error) {
	t.Helper()
	defer endCaller()
	store := newPriorityStore(nil)
	clock := newFakeClock()
	t.Cleanup(clock.expireAll)
	b := &book{
		store: store,
		timeout: func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
			store.publish(entry{Request: notes.Request{Number: "A", Text: "tea"}, Note: notes.Note{ID: "NOTE-1", Text: "tea"}})
			endCaller()
			return clock.timeout(parent, d)
		},
	}
	if ch, err := b.Changes(callerCtx, 0, testWaitBudget); !errors.Is(err, wantErr) || len(ch) != 0 {
		t.Fatalf("both-ready Changes = (%+v, %v), want empty + %v", ch, err, wantErr)
	}
	if got := store.reads.Load(); got != 1 {
		t.Fatalf("both-ready Changes reread store after caller ended: reads=%d, want 1", got)
	}
}

func testPriorityDuringWakeReread(t *testing.T) {
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	assertWakeRereadPriority(cancelCtx, t, cancel, context.Canceled)
	expired := newControllableDeadline()
	defer expired.expire()
	assertWakeRereadPriority(expired, t, expired.expire, context.DeadlineExceeded)
}

func assertWakeRereadPriority(callerCtx context.Context, t *testing.T, endCaller func(), wantErr error) {
	t.Helper()
	clock := newFakeClock()
	var wg sync.WaitGroup
	registerTeardown(t, &wg, clock)
	store := newPriorityStore(func(n int32) {
		if n == testExpectedReads {
			endCaller()
		}
	})
	done := startAsyncChanges(callerCtx, &wg, &book{store: store, timeout: clock.timeout}, 0)
	_ = nextWait(t, clock, testWaitBudget)
	store.publish(entry{Request: notes.Request{Number: "A", Text: "tea"}, Note: notes.Note{ID: "NOTE-1", Text: "tea"}})
	out := readChangesOutcome(t, done, "wake-reread priority Changes did not return")
	if !errors.Is(out.err, wantErr) || len(out.changes) != 0 {
		t.Fatalf("wake-reread Changes = (%+v, %v), want empty + %v", out.changes, out.err, wantErr)
	}
}

func testListCallerPriority(t *testing.T) {
	store := newPriorityStore(nil)
	store.publish(entry{Request: notes.Request{Number: "A", Text: "tea"}, Note: notes.Note{ID: "NOTE-1", Text: "tea"}})
	b := &book{store: store, timeout: context.WithTimeout}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if list, err := b.List(canceled); !errors.Is(err, context.Canceled) || list.At != 0 || len(list.Notes) != 0 {
		t.Fatalf("canceled List = (%+v, %v), want zero + %v", list, err, context.Canceled)
	}
	expired := newControllableDeadline()
	expired.expire()
	if list, err := b.List(expired); !errors.Is(err, context.DeadlineExceeded) || list.At != 0 || len(list.Notes) != 0 {
		t.Fatalf("expired List = (%+v, %v), want zero + %v", list, err, context.DeadlineExceeded)
	}
}

// loom:tc LDT-065-REQ#TC-28
func TestFailedWorkChildPreservesTypedStartupCause(t *testing.T) {
	dir := t.TempDir()
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: context.WithTimeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{
			InFile("Work", filepath.Join(dir, "missing", "work.notes"), ""),
			InFile("Home", filepath.Join(dir, "home.notes"), ""),
		},
	})
	names, workErr := childNamesAndErr(host.app.Children(), "Work")
	if !slices.Equal(names, []string{"Home", "Work"}) {
		t.Fatalf("children = %v, want [Home Work]", names)
	}
	if !errors.Is(workErr, os.ErrNotExist) {
		t.Fatalf("Work child.Err() = %v, want %v", workErr, os.ErrNotExist)
	}
}

func childNamesAndErr(children []*inject.Container, target string) ([]string, error) {
	names := make([]string, 0, len(children))
	var targetErr error
	for _, child := range children {
		names = append(names, child.Name())
		if child.Name() == target {
			targetErr = child.Err()
		}
	}
	return names, targetErr
}

func TestFromServerHealthPollUsesInjectedTimeoutAndRejectsNil(t *testing.T) {
	var hits atomic.Int32
	polled := make(chan struct{}, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		select {
		case polled <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"notes":[],"at":0}`))
	}))
	t.Cleanup(srv.Close)
	clock := newFakeClock()
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: clock.timeout, lockFn: fileowner.Lock, newGate: newTurnGate,
		rows: []Row{FromServer("Shared", srv.URL, "", testPollEvery)},
	})
	t.Cleanup(clock.expireAll)
	assertPollDelayGate(t, pollGate{polled: polled, clock: clock, hits: &hits})
	assertNilComponentRejections(t, host)
}

type pollGate struct {
	polled <-chan struct{}
	clock  *fakeClock
	hits   *atomic.Int32
}

func assertPollDelayGate(t *testing.T, gate pollGate) {
	t.Helper()
	awaitSignal(t, gate.polled, "initial health poll did not hit server")
	_ = nextWait(t, gate.clock, answerTime)
	delayWait := nextWait(t, gate.clock, testPollEvery)
	if got := gate.hits.Load(); got != 1 {
		t.Fatalf("server poll hits before delay expiry = %d, want 1", got)
	}
	delayWait.expire()
	awaitSignal(t, gate.polled, "second health poll did not run after delay expiry")
	if got := gate.hits.Load(); got != testExpectedReads {
		t.Fatalf("server poll hits after delay expiry = %d, want %d", got, testExpectedReads)
	}
}

type observeDeps struct {
	health *observe.Health
	meter  *observe.Meter
}

func newTestObserveDeps(t *testing.T) observeDeps {
	t.Helper()
	o := observe.New(nil)
	t.Cleanup(func() { _ = o.Close(context.Background()) })
	c, err := inject.NewContainer("deps", o.NewModule())
	if err != nil {
		t.Fatalf("new deps container: %v", err)
	}
	var deps observeDeps
	runErr := c.Run(t.Context(), inject.Command{Name: "capture", Run: func(_ context.Context, h *observe.Health, m *observe.Meter) error {
		deps = observeDeps{health: h, meter: m}
		return nil
	}})
	if runErr != nil {
		t.Fatalf("capture observe deps: %v", runErr)
	}
	return deps
}

func assertNilComponentRejections(t *testing.T, host *Host) {
	t.Helper()
	deps := newTestObserveDeps(t)
	t.Run("host", func(t *testing.T) { assertHostNilRejections(t, host) })
	t.Run("journal", func(t *testing.T) { assertJournalNilRejections(t, deps.health) })
	t.Run("book", func(t *testing.T) { assertBookNilRejections(t, deps) })
	t.Run("client", func(t *testing.T) { assertClientNilRejections(t, deps.health) })
	t.Run("TimingModule nil", func(t *testing.T) {
		if err := TimingModule(nil).Err(); !errors.Is(err, inject.ErrNil) {
			t.Fatalf("TimingModule(nil).Err() = %v, want %v", err, inject.ErrNil)
		}
	})
}

func assertHostNilRejections(t *testing.T, host *Host) {
	t.Helper()
	t.Run("Close nil ctx", func(t *testing.T) {
		if err := host.Close(nil); !errors.Is(err, ErrNilComponent) { //nolint:staticcheck // testing nil context guard
			t.Fatalf("Close(nil) = %v, want %v", err, ErrNilComponent)
		}
	})
	t.Run("Stop nil ctx", func(t *testing.T) {
		if err := host.Stop(nil, "Shared"); !errors.Is(err, ErrNilComponent) { //nolint:staticcheck // testing nil context guard
			t.Fatalf("Stop(nil) = %v, want %v", err, ErrNilComponent)
		}
	})
	t.Run("Restart nil ctx", func(t *testing.T) {
		if err := host.Restart(nil, "Shared"); !errors.Is(err, ErrNilComponent) { //nolint:staticcheck // testing nil context guard
			t.Fatalf("Restart(nil) = %v, want %v", err, ErrNilComponent)
		}
	})
	t.Run("startHost", assertStartHostNilConfigs)
}

func assertStartHostNilConfigs(t *testing.T) {
	t.Helper()
	t.Run("nil ctx", func(t *testing.T) {
		valid := hostConfig{name: "bad", timeout: context.WithTimeout, lockFn: fileowner.Lock, newGate: newTurnGate}
		if h, err := startHost(nil, valid); h != nil || !errors.Is(err, ErrNilComponent) { //nolint:staticcheck // testing nil context guard
			t.Fatalf("startHost(nil ctx) = (%v, %v), want nil + %v", h, err, ErrNilComponent)
		}
	})
	tests := []struct {
		name string
		cfg  hostConfig
	}{
		{name: "nil timeout", cfg: hostConfig{name: "bad", lockFn: fileowner.Lock, newGate: newTurnGate}},
		{name: "nil locker", cfg: hostConfig{name: "bad", timeout: context.WithTimeout, newGate: newTurnGate}},
		{name: "nil gate", cfg: hostConfig{name: "bad", timeout: context.WithTimeout, lockFn: fileowner.Lock}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if h, err := startHost(t.Context(), tt.cfg); h != nil || !errors.Is(err, ErrNilComponent) {
				t.Fatalf("startHost(%s) = (%v, %v), want nil + %v", tt.name, h, err, ErrNilComponent)
			}
		})
	}
}

func assertJournalNilRejections(t *testing.T, health *observe.Health) {
	t.Helper()
	handoff := &fileHandoff{path: filepath.Join(t.TempDir(), "j.notes")}
	tests := []struct {
		name string
		opts journalOptions
	}{
		{name: "nil health", opts: journalOptions{handoff: handoff, wrapSink: fileSyncWriter}},
		{name: "nil handoff", opts: journalOptions{health: health, wrapSink: fileSyncWriter}},
		{name: "nil wrapSink", opts: journalOptions{health: health, handoff: handoff}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if j, err := newJournal(tt.opts); j != nil || !errors.Is(err, ErrNilComponent) {
				t.Fatalf("newJournal(%s) = (%v, %v), want nil + %v", tt.name, j, err, ErrNilComponent)
			}
		})
	}
}

func assertBookNilRejections(t *testing.T, deps observeDeps) {
	t.Helper()
	j := &journal{health: deps.health, handoff: &fileHandoff{path: "j"}, wrapSink: fileSyncWriter}
	store, gate := newPublishedStore(), newTurnGate()
	tests := []struct {
		name string
		opts bookOptions
	}{
		{name: "nil journal", opts: bookOptions{meter: deps.meter, timeout: context.WithTimeout, store: store, gate: gate}},
		{name: "nil meter", opts: bookOptions{journal: j, timeout: context.WithTimeout, store: store, gate: gate}},
		{name: "nil timeout", opts: bookOptions{journal: j, meter: deps.meter, store: store, gate: gate}},
		{name: "nil store", opts: bookOptions{journal: j, meter: deps.meter, timeout: context.WithTimeout, gate: gate}},
		{name: "nil gate", opts: bookOptions{journal: j, meter: deps.meter, timeout: context.WithTimeout, store: store}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if b, err := newBook(tt.opts); b != nil || !errors.Is(err, ErrNilComponent) {
				t.Fatalf("newBook(%s) = (%v, %v), want nil + %v", tt.name, b, err, ErrNilComponent)
			}
		})
	}
}

func assertClientNilRejections(t *testing.T, health *observe.Health) {
	t.Helper()
	httpClient := newRemoteHTTPClient()
	tests := []struct {
		name string
		opts clientOptions
	}{
		{name: "nil health", opts: clientOptions{address: "http://127.0.0.1", every: testPollEvery, timeout: context.WithTimeout, http: httpClient}},
		{name: "nil timeout", opts: clientOptions{address: "http://127.0.0.1", every: testPollEvery, health: health, http: httpClient}},
		{name: "nil http", opts: clientOptions{address: "http://127.0.0.1", every: testPollEvery, health: health, timeout: context.WithTimeout}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if c, err := newClient(tt.opts); c != nil || !errors.Is(err, ErrNilComponent) {
				t.Fatalf("newClient(%s) = (%v, %v), want nil + %v", tt.name, c, err, ErrNilComponent)
			}
		})
	}
}

func startControlledHost(t *testing.T, cfg hostConfig) *Host {
	t.Helper()
	host, err := startHost(t.Context(), cfg)
	if err != nil {
		t.Fatalf("startHost: %v", err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	return host
}

type errOutcome struct {
	err      error
	panicVal any
}

type writeOutcome struct {
	res      notes.Result
	panicVal any
}

type changesOutcome struct {
	changes  []notes.Change
	err      error
	panicVal any
}

func startHeldCall(wg *sync.WaitGroup, svc notes.Notes) <-chan errOutcome {
	done := make(chan errOutcome, 1)
	wg.Go(func() {
		defer recoverErrOutcome(done)
		list, err := svc.List(context.Background())
		if err == nil && (list.At != 0 || len(list.Notes) != 0) {
			err = errors.New("unexpected non-empty held list")
		}
		done <- errOutcome{err: err}
	})
	return done
}

func startCloseCall(ctx context.Context, wg *sync.WaitGroup, host *Host) <-chan errOutcome {
	done := make(chan errOutcome, 1)
	wg.Go(func() {
		defer recoverErrOutcome(done)
		done <- errOutcome{err: host.Close(ctx)}
	})
	return done
}

func startStopCall(ctx context.Context, wg *sync.WaitGroup, host *Host, instance string) <-chan errOutcome {
	done := make(chan errOutcome, 1)
	wg.Go(func() {
		defer recoverErrOutcome(done)
		done <- errOutcome{err: host.Stop(ctx, instance)}
	})
	return done
}

func startRestartCall(ctx context.Context, wg *sync.WaitGroup, host *Host, instance string) <-chan errOutcome {
	done := make(chan errOutcome, 1)
	wg.Go(func() {
		defer recoverErrOutcome(done)
		done <- errOutcome{err: host.Restart(ctx, instance)}
	})
	return done
}

func startAsyncWrite(ctx context.Context, wg *sync.WaitGroup, svc notes.Notes, req notes.Request) <-chan writeOutcome {
	done := make(chan writeOutcome, 1)
	wg.Go(func() {
		defer recoverWriteOutcome(done)
		done <- writeOutcome{res: svc.Write(ctx, req)}
	})
	return done
}

func startAsyncChanges(ctx context.Context, wg *sync.WaitGroup, svc notes.Notes, after notes.Position) <-chan changesOutcome {
	done := make(chan changesOutcome, 1)
	wg.Go(func() {
		defer recoverChangesOutcome(done)
		changes, err := svc.Changes(ctx, after, testWaitBudget)
		done <- changesOutcome{changes: changes, err: err}
	})
	return done
}

func recoverErrOutcome(out chan<- errOutcome) {
	if v := recover(); v != nil {
		out <- errOutcome{panicVal: v}
	}
}

func recoverWriteOutcome(out chan<- writeOutcome) {
	if v := recover(); v != nil {
		out <- writeOutcome{panicVal: v}
	}
}

func recoverChangesOutcome(out chan<- changesOutcome) {
	if v := recover(); v != nil {
		out <- changesOutcome{panicVal: v}
	}
}

func closeOnce(t *testing.T, ch chan struct{}) func() {
	t.Helper()
	var once sync.Once
	fn := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(fn)
	return fn
}

func awaitSignal(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testDeadline)
	defer cancel()
	select {
	case <-ch:
	case <-waitCtx.Done():
		t.Fatal(msg)
	}
}

type waitSpec struct {
	limit time.Duration
	msg   string
}

func readErrOutcome(t *testing.T, ch <-chan errOutcome, msg string) error {
	t.Helper()
	return readErrWithin(t, ch, waitSpec{limit: testDeadline, msg: msg})
}

func readErrWithin(t *testing.T, ch <-chan errOutcome, spec waitSpec) error {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), spec.limit)
	defer cancel()
	select {
	case out := <-ch:
		if out.panicVal != nil {
			t.Fatalf("async goroutine panicked: %v", out.panicVal)
		}
		return out.err
	case <-waitCtx.Done():
		t.Fatal(spec.msg)
		return nil
	}
}

func readWriteOutcome(t *testing.T, ch <-chan writeOutcome, msg string) notes.Result {
	t.Helper()
	return readWriteWithin(t, ch, waitSpec{limit: testDeadline, msg: msg})
}

func readWriteWithin(t *testing.T, ch <-chan writeOutcome, spec waitSpec) notes.Result {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), spec.limit)
	defer cancel()
	select {
	case out := <-ch:
		if out.panicVal != nil {
			t.Fatalf("async write goroutine panicked: %v", out.panicVal)
		}
		return out.res
	case <-waitCtx.Done():
		t.Fatal(spec.msg)
		return notes.Result{}
	}
}

func readChangesOutcome(t *testing.T, ch <-chan changesOutcome, msg string) changesOutcome {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testDeadline)
	defer cancel()
	select {
	case out := <-ch:
		if out.panicVal != nil {
			t.Fatalf("async Changes goroutine panicked: %v", out.panicVal)
		}
		return out
	case <-waitCtx.Done():
		t.Fatal(msg)
		return changesOutcome{}
	}
}

func writeSeedFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), journalFileMode); err != nil {
		t.Fatalf("write seed %s: %v", path, err)
	}
}

func readAllBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func assertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got := readAllBytes(t, path)
	if !bytes.Equal(got, want) {
		t.Fatalf("file %s bytes changed:\ngot:  %q\nwant: %q", path, got, want)
	}
}

func openAndLockFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, journalFileMode)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if err := fileowner.Lock(file); err != nil {
		t.Fatalf("lock %s: %v", path, err)
	}
	return file
}

func assertLockable(t *testing.T, path string) {
	t.Helper()
	file := openAndLockFile(t, path)
	if err := file.Close(); err != nil {
		t.Fatalf("close unlocked file %s: %v", path, err)
	}
}
