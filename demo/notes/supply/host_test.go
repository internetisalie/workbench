package supply

import (
	"bytes"
	"context"
	"errors"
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
	"time"

	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/internal/fileowner"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	testDeadline      = 10 * time.Second
	testWaitBudget    = 5 * time.Second
	testPollEvery     = 20 * time.Millisecond
	testClockBuf      = 32
	testRereadBuf     = 16
	testExpectedReads = 2
	testThirdRead     = 3
	seedJournal       = "{\"request\":{\"number\":\"A\",\"text\":\"tea\"},\"note\":{\"id\":\"NOTE-1\",\"text\":\"tea\"}}\n{\"request\":"
)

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
		name: "demo", log: logs, timeout: clock.timeout, lockFn: fileowner.Lock,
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

// loom:tc LDT-065-REQ#TC-29
func TestAliasDetectionPrecedesLockCalls(t *testing.T) {
	dir := t.TempDir()
	workPath := filepath.Join(dir, "work.notes")
	writeSeedFile(t, workPath, seedJournal)
	symPath := filepath.Join(dir, "sym.notes")
	if err := os.Symlink(workPath, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	hardPath := filepath.Join(dir, "hard.notes")
	if err := os.Link(workPath, hardPath); err != nil {
		t.Fatalf("hard link: %v", err)
	}
	aliases := []struct {
		name string
		path string
	}{
		{name: "identical", path: workPath},
		{name: "dot segment", path: filepath.Join(dir, ".", "work.notes")},
		{name: "symlink", path: symPath},
		{name: "hard link", path: hardPath},
	}
	for _, tt := range aliases {
		t.Run(tt.name, func(t *testing.T) {
			assertAliasFailsBeforeLocking(t, workPath, tt.path)
		})
	}
}

func assertAliasFailsBeforeLocking(t *testing.T, workPath, homePath string) {
	t.Helper()
	var lockCalls atomic.Int32
	_, err := startHost(t.Context(), hostConfig{
		name:    "demo",
		timeout: context.WithTimeout,
		lockFn: func(file *os.File) error {
			lockCalls.Add(1)
			return fileowner.Lock(file)
		},
		rows: []Row{InFile("Work", workPath, ""), InFile("Home", homePath, "")},
	})
	if !errors.Is(err, ErrFileConflict) {
		t.Fatalf("startHost alias err = %v, want %v", err, ErrFileConflict)
	}
	if !strings.Contains(err.Error(), "Work") || !strings.Contains(err.Error(), "Home") {
		t.Fatalf("conflict error %q must name both Work and Home", err.Error())
	}
	if got := lockCalls.Load(); got != 0 {
		t.Fatalf("lockFn called %d times on aliased batch, want 0", got)
	}
	assertFileBytes(t, workPath, []byte(seedJournal))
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
	lockFn := buildSecondFailureLocker(t, homePath, rollbackLockerConfig{failErr: wantErr, holdExtern: holdExtern})
	_, err := startHost(t.Context(), hostConfig{
		name: "demo", timeout: context.WithTimeout, lockFn: lockFn,
		rows: []Row{InFile("Work", workPath, ""), InFile("Home", homePath, "")},
	})
	if !errors.Is(err, ErrFileConflict) || !errors.Is(err, wantErr) {
		t.Fatalf("startHost err = %v, want %v and %v", err, ErrFileConflict, wantErr)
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
		holder := openAndLockFile(t, homePath)
		t.Cleanup(func() { _ = holder.Close() })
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
	t.Run("live alias rejected before lock call", testRestartAliasBeforeLock)
	t.Run("external lock on distinct file rejected", testRestartExternalLock)
}

func testRestartAliasBeforeLock(t *testing.T) {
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
		rows: []Row{InFile("Work", workPath, ""), InFile("Home", homePath, "")},
	})
	assertRestartAliasSkipsLock(t, host, restartAliasTarget{workPath: workPath, homePath: homePath, lockCalls: &lockCalls})
}

type restartAliasTarget struct {
	workPath  string
	homePath  string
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
	if err := os.Symlink(target.homePath, target.workPath); err != nil {
		t.Fatalf("symlink Work->Home: %v", err)
	}
	before := target.lockCalls.Load()
	err := host.Restart(t.Context(), "Work")
	if !errors.Is(err, ErrFileConflict) || !strings.Contains(err.Error(), "Home") {
		t.Fatalf("Restart alias err = %v, want ErrFileConflict naming Home", err)
	}
	if got := target.lockCalls.Load() - before; got != 0 {
		t.Fatalf("lockFn called %d times on aliased Restart, want 0", got)
	}
}

func testRestartExternalLock(t *testing.T) {
	dir := t.TempDir()
	workPath, homePath := filepath.Join(dir, "work.notes"), filepath.Join(dir, "home.notes")
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: context.WithTimeout, lockFn: fileowner.Lock,
		rows: []Row{InFile("Work", workPath, ""), InFile("Home", homePath, "")},
	})
	if err := host.Stop(t.Context(), "Work"); err != nil {
		t.Fatalf("Stop Work: %v", err)
	}
	writeSeedFile(t, workPath, seedJournal)
	holder := openAndLockFile(t, workPath)
	t.Cleanup(func() { _ = holder.Close() })
	if err := host.Restart(t.Context(), "Work"); !errors.Is(err, ErrFileConflict) || !errors.Is(err, fileowner.ErrHeld) {
		t.Fatalf("Restart locked err = %v, want ErrFileConflict + ErrHeld", err)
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
	if r := svc.Write(t.Context(), notes.Request{Number: "A", Text: "tea"}); r.Outcome != notes.Accepted {
		t.Fatalf("seed write = %+v, want accepted", r)
	}
	assertDefensiveListCopy(t, svc)
	verifyStalledSyncReaders(t, svc, check)
}

func setupStalledSyncHost(t *testing.T) (notes.Notes, stalledSyncCheck) {
	t.Helper()
	check := stalledSyncCheck{clock: newFakeClock(), entered: make(chan struct{}), release: make(chan struct{})}
	row := InFile("Work", filepath.Join(t.TempDir(), "work.notes"), "")
	row.local.wrapSink = func(file *os.File) syncWriter {
		return &gatedSink{file: file, stallAt: 2, entered: check.entered, release: check.release}
	}
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: check.clock.timeout, lockFn: fileowner.Lock, rows: []Row{row},
	})
	return Of(host, "Work"), check
}

func assertDefensiveListCopy(t *testing.T, svc notes.Notes) {
	t.Helper()
	got, err := svc.List(t.Context())
	if err != nil || len(got.Notes) != 1 || got.Notes[0].Text != "tea" {
		t.Fatalf("initial List = %+v, %v", got, err)
	}
	got.Notes[0].Text = "corrupted"
	again, err := svc.List(t.Context())
	if err != nil || !slices.Equal(again.Notes, []notes.Note{{ID: "NOTE-1", Text: "tea"}}) || again.At != 1 {
		t.Fatalf("List after caller mutation = %+v, %v", again, err)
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
		runPoisonCase(t, true, 1)
	})
	t.Run("sync failure after complete line", func(t *testing.T) {
		runPoisonCase(t, false, 2)
	})
}

func runPoisonCase(t *testing.T, partialAppend bool, wantReopenPos notes.Position) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "work.notes")
	fault := errors.New("disk fault")
	row := InFile("Work", path, "")
	row.local.wrapSink = func(file *os.File) syncWriter {
		return &failingSink{file: file, failAt: 2, partialAppend: partialAppend, failErr: fault}
	}
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: context.WithTimeout, lockFn: fileowner.Lock, rows: []Row{row},
	})
	svc := Of(host, "Work")
	if r := svc.Write(t.Context(), notes.Request{Number: "A", Text: "tea"}); r.Outcome != notes.Accepted {
		t.Fatalf("seed A = %+v", r)
	}
	assertPoisonedWriteSequence(t, host, path)
	if err := host.Close(context.Background()); err != nil {
		t.Fatalf("close poisoned host: %v", err)
	}
	assertReopenAndReplayB(t, path, wantReopenPos)
}

func assertPoisonedWriteSequence(t *testing.T, host *Host, path string) {
	t.Helper()
	svc := Of(host, "Work")
	if r := svc.Write(t.Context(), notes.Request{Number: "B", Text: "milk"}); r.Outcome != notes.Unknown || r.Reason == "" {
		t.Fatalf("failed write B = %+v, want unknown with reason", r)
	}
	if view := Health(host, "Work"); view.State != observe.Failed {
		t.Fatalf("Work health after fault = %+v, want failed", view)
	}
	bytesAfterB := readAllBytes(t, path)
	if r := svc.Write(t.Context(), notes.Request{Number: "C", Text: "oat"}); r.Outcome != notes.Refused {
		t.Fatalf("write C after poison = %+v, want refused", r)
	}
	assertFileBytes(t, path, bytesAfterB)
	assertListAtOne(t, svc)
}

func assertReopenAndReplayB(t *testing.T, path string, wantReopenPos notes.Position) {
	t.Helper()
	reopened, err := Start(t.Context(), "reopen", nil, InFile("Work", path, ""))
	if err != nil {
		t.Fatalf("reopen Start: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	svc := Of(reopened, "Work")
	if list, listErr := svc.List(t.Context()); listErr != nil || list.At != wantReopenPos {
		t.Fatalf("reopened List = %+v, %v; want position %d", list, listErr, wantReopenPos)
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
		name: "demo", timeout: clock.timeout, lockFn: fileowner.Lock,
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
	res := target.writer.Write(t.Context(), notes.Request{Number: "A", Text: "news"})
	if res.Outcome != notes.Accepted {
		t.Fatalf("write news = %+v, want accepted", res)
	}
	assertWakeDelivered(t, done, res.Note)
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
		name: "demo", timeout: clock.timeout, lockFn: fileowner.Lock,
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
	if _, err := fix.serverSvc.List(t.Context()); err != nil {
		t.Fatalf("server affected by client Stop: %v", err)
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
		name: "server", timeout: serverClock.timeout, lockFn: fileowner.Lock,
		rows: []Row{InFile("Server", filepath.Join(t.TempDir(), "server.notes"), "")},
	})
	srv := httptest.NewServer(Handler(Of(serverHost, "Server")))
	t.Cleanup(srv.Close)
	t.Cleanup(serverClock.expireAll)
	clientHost := startControlledHost(t, hostConfig{
		name: "client", timeout: context.WithTimeout, lockFn: fileowner.Lock,
		rows: []Row{FromServer("Shared", srv.URL, "", testPollEvery)},
	})
	return remoteFixture{
		serverHost: serverHost, clientHost: clientHost, serverClock: serverClock,
		serverSvc: Of(serverHost, "Server"), clientSvc: Of(clientHost, "Shared"),
	}
}

// loom:tc LDT-065-REQ#TC-30
func TestBookChangesUsesOneDerivedContextAcrossWake(t *testing.T) {
	t.Run("expires empty on single budget after observed wakes", testSingleBudgetExpiresAfterWakes)
	t.Run("delivers committed change after observed spurious wake", testSingleBudgetDeliversAfterWake)
}

type observedBook struct {
	book         *book
	clock        *fakeClock
	rereads      <-chan int
	timeoutCalls *atomic.Int32
}

func newObservedBook() observedBook {
	clock := newFakeClock()
	calls := &atomic.Int32{}
	rereads := make(chan int, testRereadBuf)
	var reads atomic.Int32
	b := &book{
		timeout: func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
			calls.Add(1)
			return clock.timeout(parent, d)
		},
	}
	b.since = func(after notes.Position) ([]notes.Change, <-chan struct{}, error) {
		changes, ch, err := readBookSince(b, after)
		rereads <- int(reads.Add(1))
		return changes, ch, err
	}
	b.state.init(nil)
	return observedBook{book: b, clock: clock, rereads: rereads, timeoutCalls: calls}
}

func testSingleBudgetExpiresAfterWakes(t *testing.T) {
	obs := newObservedBook()
	var wg sync.WaitGroup
	registerTeardown(t, &wg, obs.clock)
	done := startAsyncChanges(t.Context(), &wg, obs.book, 0)
	wait := awaitInitialBookWait(t, obs)
	assertObservedSpuriousWake(t, obs, testExpectedReads)
	assertObservedSpuriousWake(t, obs, testThirdRead)
	wait.expire()
	out := readChangesOutcome(t, done, "Changes did not return after single derived wait expired")
	if out.err != nil || len(out.changes) != 0 || obs.timeoutCalls.Load() != 1 {
		t.Fatalf("Changes = (%+v, %v), timeoutCalls = %d; want empty, nil, 1", out.changes, out.err, obs.timeoutCalls.Load())
	}
}

func testSingleBudgetDeliversAfterWake(t *testing.T) {
	obs := newObservedBook()
	var wg sync.WaitGroup
	registerTeardown(t, &wg, obs.clock)
	done := startAsyncChanges(t.Context(), &wg, obs.book, 0)
	_ = awaitInitialBookWait(t, obs)
	assertObservedSpuriousWake(t, obs, testExpectedReads)
	wantNote := notes.Note{ID: "NOTE-1", Text: "tea"}
	publishDirectEntry(obs.book, entry{Request: notes.Request{Number: "A", Text: "tea"}, Note: wantNote})
	out := readChangesOutcome(t, done, "Changes did not wake for committed entry after spurious wake")
	if out.err != nil || !slices.Equal(out.changes, []notes.Change{{At: 1, Note: wantNote}}) || obs.timeoutCalls.Load() != 1 {
		t.Fatalf("Changes = (%+v, %v), timeoutCalls = %d; want [{1 %+v}], nil, 1", out.changes, out.err, obs.timeoutCalls.Load(), wantNote)
	}
}

func awaitInitialBookWait(t *testing.T, obs observedBook) waitHandle {
	t.Helper()
	awaitInt(t, obs.rereads, 1)
	wait := nextWait(t, obs.clock, testWaitBudget)
	if got := obs.timeoutCalls.Load(); got != 1 {
		t.Fatalf("timeout calls at initial wait = %d, want 1", got)
	}
	return wait
}

func assertObservedSpuriousWake(t *testing.T, obs observedBook, wantRead int) {
	t.Helper()
	pulseBookWake(obs.book)
	awaitInt(t, obs.rereads, wantRead)
	if got := obs.timeoutCalls.Load(); got != 1 {
		t.Fatalf("timeout calls after wake %d = %d, want 1", wantRead, got)
	}
	if queued := len(obs.clock.waits); queued != 0 {
		t.Fatalf("unexpected extra timeout registrations queued after wake: %d", queued)
	}
}

func pulseBookWake(b *book) {
	b.pubMu.Lock()
	close(b.state.changed)
	b.state.changed = make(chan struct{})
	b.pubMu.Unlock()
}

func publishDirectEntry(b *book, e entry) {
	b.pubMu.Lock()
	b.state.publish(e)
	b.pubMu.Unlock()
}

// loom:tc LDT-065-REQ#TC-28
func TestFailedWorkChildPreservesTypedStartupCause(t *testing.T) {
	dir := t.TempDir()
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: context.WithTimeout, lockFn: fileowner.Lock,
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
		polled <- struct{}{}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"notes":[],"at":0}`))
	}))
	t.Cleanup(srv.Close)
	clock := newFakeClock()
	host := startControlledHost(t, hostConfig{
		name: "demo", timeout: clock.timeout, lockFn: fileowner.Lock,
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

func assertNilComponentRejections(t *testing.T, host *Host) {
	t.Helper()
	if err := host.Close(nil); !errors.Is(err, ErrNilComponent) { //nolint:staticcheck // testing nil context guard
		t.Fatalf("Close(nil) = %v, want %v", err, ErrNilComponent)
	}
	if _, err := startHost(t.Context(), hostConfig{name: "bad", lockFn: fileowner.Lock}); !errors.Is(err, ErrNilComponent) {
		t.Fatalf("startHost(nil timeout) = %v, want %v", err, ErrNilComponent)
	}
	if _, err := startHost(t.Context(), hostConfig{name: "bad", timeout: context.WithTimeout}); !errors.Is(err, ErrNilComponent) {
		t.Fatalf("startHost(nil locker) = %v, want %v", err, ErrNilComponent)
	}
	if _, err := newBook(nil, nil, nil); !errors.Is(err, ErrNilComponent) {
		t.Fatalf("newBook(nil) = %v, want %v", err, ErrNilComponent)
	}
	if _, err := newClient(clientOptions{}); !errors.Is(err, ErrNilComponent) {
		t.Fatalf("newClient(empty) = %v, want %v", err, ErrNilComponent)
	}
	if err := TimingModule(nil).Err(); !errors.Is(err, inject.ErrNil) {
		t.Fatalf("TimingModule(nil).Err() = %v, want %v", err, inject.ErrNil)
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
		_, err := svc.List(context.Background())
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

func awaitInt(t *testing.T, ch <-chan int, want int) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testDeadline)
	defer cancel()
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("observed reread count = %d, want %d", got, want)
		}
	case <-waitCtx.Done():
		t.Fatalf("timed out waiting for reread count %d", want)
	}
}

func readErrOutcome(t *testing.T, ch <-chan errOutcome, msg string) error {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testDeadline)
	defer cancel()
	select {
	case out := <-ch:
		if out.panicVal != nil {
			t.Fatalf("async goroutine panicked: %v", out.panicVal)
		}
		return out.err
	case <-waitCtx.Done():
		t.Fatal(msg)
		return nil
	}
}

func readWriteOutcome(t *testing.T, ch <-chan writeOutcome, msg string) notes.Result {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(t.Context(), testDeadline)
	defer cancel()
	select {
	case out := <-ch:
		if out.panicVal != nil {
			t.Fatalf("async write goroutine panicked: %v", out.panicVal)
		}
		return out.res
	case <-waitCtx.Done():
		t.Fatal(msg)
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
	if err := fileowner.Lock(file); err != nil {
		_ = file.Close()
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
