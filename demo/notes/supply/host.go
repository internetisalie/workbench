package supply

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/internal/fileowner"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	defaultCloseTimeout = inject.DefaultStopTimeout
	timingModuleName    = "notes-timing"
	hostCommandName     = "host"
)

var (
	// ErrNilComponent indicates a required dependency was nil.
	ErrNilComponent = errors.New("nil component")
	// ErrInvalidRow indicates a structural fault in a supply row definition.
	ErrInvalidRow = errors.New("invalid supply row")
	// ErrFileConflict indicates aliased journal files or a locked journal descriptor.
	ErrFileConflict = errors.New("journal file ownership conflict")
)

// TimingModule offers a timeout function to demo providers and plan inspection.
func TimingModule(timeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)) *inject.Module {
	return inject.NewModule(timingModuleName,
		inject.Value[timeoutFunc](timeout),
		inject.Offers[timeoutFunc](),
	)
}

// Row is one instance: its name and the module that supplies its notes.
type Row struct {
	Instance string
	Module   *inject.Module
	local    *fileHandoff
}

type closeSettler interface {
	Close(context.Context) error
	State() inject.State
}

type rootOutcome struct {
	err         error
	cmdReturned bool
	panicErr    error
}

type hostConfig struct {
	name    string
	log     slog.Handler
	timeout timeoutFunc
	lockFn  func(*os.File) error
	newGate func() turnGate
	rows    []Row
}

type instanceSlot struct {
	op       turnGate
	row      Row
	child    *inject.Container
	handle   *inject.Handle[notes.Notes]
	liveInfo os.FileInfo
}

type hostCloser struct {
	once    sync.Once
	settled chan struct{}
	rootWG  sync.WaitGroup
	closeWG sync.WaitGroup
	rootErr chan rootOutcome
	closed  atomic.Bool
	err     error
}

func (c *hostCloser) startRoot(ctx context.Context, app *inject.Container) error {
	started := make(chan struct{})
	runCtx := context.WithoutCancel(ctx)
	c.rootWG.Go(func() { runHostRoot(runCtx, app, started, c.rootErr) })
	select {
	case <-started:
		return nil
	case res := <-c.rootErr:
		c.rootWG.Wait()
		return errors.Join(res.err, res.panicErr)
	}
}

func runHostRoot(ctx context.Context, app *inject.Container, started chan struct{}, out chan<- rootOutcome) {
	var res rootOutcome
	defer func() {
		if v := recover(); v != nil {
			res.panicErr = fmt.Errorf("host root panicked: %v", v)
		}
		out <- res
	}()
	res.err = app.Run(ctx, inject.Command{Name: hostCommandName, Run: func(cmdCtx context.Context) error {
		close(started)
		<-cmdCtx.Done()
		res.cmdReturned = true
		return nil
	}})
}

func (c *hostCloser) begin(app closeSettler, o *observe.Observer) {
	c.once.Do(func() {
		c.closed.Store(true)
		c.closeWG.Go(func() { c.settle(app, o) })
	})
}

func (c *hostCloser) settle(app closeSettler, o *observe.Observer) {
	defer close(c.settled)
	defer func() {
		if v := recover(); v != nil {
			c.err = errors.Join(c.err, fmt.Errorf("host close panicked: %v", v))
		}
	}()
	finalErr, overrunErr := settleContainerClose(app)
	root := <-c.rootErr
	c.rootWG.Wait()
	obsErr := o.Close(context.Background())
	c.err = combineCloseErrors(closeOutcomes{
		finalErr:   finalErr,
		overrunErr: overrunErr,
		obsErr:     obsErr,
		root:       root,
	})
}

func (c *hostCloser) wait(ctx context.Context, name string, timeout timeoutFunc) error {
	select {
	case <-c.settled:
		c.closeWG.Wait()
		return c.err
	default:
	}
	waitCtx, cancel := timeout(ctx, defaultCloseTimeout)
	defer cancel()
	select {
	case <-c.settled:
		c.closeWG.Wait()
		return c.err
	case <-waitCtx.Done():
		if ctx.Err() != nil {
			return fmt.Errorf("close host %q: %w: %w", name, inject.ErrNotStopped, ctx.Err())
		}
		return fmt.Errorf("close host %q timed out: %w", name, inject.ErrNotStopped)
	}
}

// Host runs a root container and one child of it for each row.
type Host struct {
	o       *observe.Observer
	app     *inject.Container
	timeout timeoutFunc
	lockFn  func(*os.File) error
	closing *hostCloser

	mu    sync.Mutex
	slots map[string]*instanceSlot
}

// Start runs the rows. Ordinary open or journal parse failures remain visible as failed row health.
func Start(ctx context.Context, name string, log slog.Handler, rows ...Row) (*Host, error) {
	return startHost(ctx, hostConfig{
		name:    name,
		log:     log,
		timeout: context.WithTimeout,
		lockFn:  fileowner.Lock,
		newGate: newTurnGate,
		rows:    rows,
	})
}

func startHost(ctx context.Context, cfg hostConfig) (*Host, error) {
	if err := validateHostConfig(ctx, cfg); err != nil {
		return nil, err
	}
	prepared, err := prepareLocalBatch(cfg.rows, cfg.lockFn)
	if err != nil {
		return nil, err
	}
	h, err := bootHostRoot(ctx, cfg)
	if err != nil {
		closePreparedBatch(prepared)
		return nil, err
	}
	if err := startAllRows(ctx, h, cfg.rows, prepared); err != nil {
		closePreparedBatch(prepared)
		return nil, errors.Join(err, h.Close(context.WithoutCancel(ctx)))
	}
	return h, nil
}

func validateHostConfig(ctx context.Context, cfg hostConfig) error {
	if ctx == nil {
		return fmt.Errorf("start host: context: %w", ErrNilComponent)
	}
	if cfg.timeout == nil {
		return fmt.Errorf("start host: timeout: %w", ErrNilComponent)
	}
	if cfg.lockFn == nil {
		return fmt.Errorf("start host: locker: %w", ErrNilComponent)
	}
	if cfg.newGate == nil {
		return fmt.Errorf("start host: gate: %w", ErrNilComponent)
	}
	return validateRows(cfg.rows)
}

func validateRows(rows []Row) error {
	seen := make(map[string]struct{}, len(rows))
	for i := range rows {
		if err := validateOneRow(i, rows[i], seen); err != nil {
			return err
		}
		seen[rows[i].Instance] = struct{}{}
	}
	return nil
}

func validateOneRow(index int, row Row, seen map[string]struct{}) error {
	if strings.TrimSpace(row.Instance) == "" {
		return fmt.Errorf("row %d: empty instance name: %w", index, ErrInvalidRow)
	}
	if strings.Contains(row.Instance, "/") {
		return fmt.Errorf("instance %q: name cannot contain '/': %w", row.Instance, ErrInvalidRow)
	}
	if _, dup := seen[row.Instance]; dup {
		return fmt.Errorf("duplicate instance %q: %w", row.Instance, ErrInvalidRow)
	}
	if row.Module == nil {
		return fmt.Errorf("instance %q: module is nil: %w", row.Instance, ErrInvalidRow)
	}
	if err := row.Module.Err(); err != nil {
		return fmt.Errorf("instance %q: %w: %w", row.Instance, ErrInvalidRow, err)
	}
	return nil
}

type openedLocal struct {
	instance string
	path     string
	file     *os.File
	info     os.FileInfo
}

func prepareLocalBatch(rows []Row, lockFn func(*os.File) error) (map[string]*preparedFile, error) {
	prepared := make(map[string]*preparedFile, len(rows))
	opened, err := openLocalBatch(rows, prepared)
	if err != nil {
		closePreparedBatch(prepared)
		return nil, err
	}
	if err := checkBatchAliases(opened); err != nil {
		closePreparedBatch(prepared)
		return nil, err
	}
	if err := lockOpenedBatch(opened, lockFn); err != nil {
		closePreparedBatch(prepared)
		return nil, err
	}
	return prepared, nil
}

func openLocalBatch(rows []Row, prepared map[string]*preparedFile) ([]openedLocal, error) {
	opened := make([]openedLocal, 0, len(rows))
	for i := range rows {
		row := rows[i]
		if row.local == nil {
			continue
		}
		item, err := openLocalRow(row, prepared)
		if err != nil {
			return nil, err
		}
		if item.file != nil {
			opened = append(opened, item)
		}
	}
	return opened, nil
}

func openLocalRow(row Row, prepared map[string]*preparedFile) (openedLocal, error) {
	file, openErr := os.OpenFile(row.local.path, os.O_CREATE|os.O_RDWR, journalFileMode)
	if openErr != nil {
		prepared[row.Instance] = &preparedFile{openErr: openErr}
		return openedLocal{}, nil
	}
	info, statErr := file.Stat()
	if statErr != nil {
		return openedLocal{}, errors.Join(
			fmt.Errorf("instance %q (%q): stat failed: %w", row.Instance, row.local.path, statErr),
			file.Close(),
		)
	}
	prepared[row.Instance] = &preparedFile{file: file, info: info}
	return openedLocal{instance: row.Instance, path: row.local.path, file: file, info: info}, nil
}

func checkBatchAliases(opened []openedLocal) error {
	for i := range opened {
		for j := i + 1; j < len(opened); j++ {
			if os.SameFile(opened[i].info, opened[j].info) {
				return fmt.Errorf(
					"instances %q and %q use the same journal file (%q and %q): %w; use distinct files or wait for the other writer to close",
					opened[i].instance, opened[j].instance, opened[i].path, opened[j].path, ErrFileConflict,
				)
			}
		}
	}
	return nil
}

func lockOpenedBatch(opened []openedLocal, lockFn func(*os.File) error) error {
	for i := range opened {
		if err := lockFn(opened[i].file); err != nil {
			return fmt.Errorf(
				"instance %q (%q): %w: %w; use distinct files or close other writers",
				opened[i].instance, opened[i].path, ErrFileConflict, err,
			)
		}
	}
	return nil
}

func closePreparedBatch(prepared map[string]*preparedFile) {
	for key, p := range prepared {
		if p != nil && p.file != nil {
			_ = p.file.Close()
			p.file = nil
		}
		delete(prepared, key)
	}
}

func bootHostRoot(ctx context.Context, cfg hostConfig) (*Host, error) {
	o := observe.New(cfg.log)
	app, err := inject.NewContainer(cfg.name, o.NewModule(), TimingModule(cfg.timeout))
	if err != nil {
		return nil, errors.Join(err, o.Close(context.WithoutCancel(ctx)))
	}
	closer := &hostCloser{settled: make(chan struct{}), rootErr: make(chan rootOutcome, 1)}
	if err := closer.startRoot(ctx, app); err != nil {
		var finalErr, overrunErr error
		if errors.Is(err, inject.ErrNotStopped) {
			finalErr, overrunErr = settleContainerClose(app)
		}
		return nil, errors.Join(err, finalErr, overrunErr, o.Close(context.WithoutCancel(ctx)))
	}
	slots := make(map[string]*instanceSlot, len(cfg.rows))
	for i := range cfg.rows {
		slots[cfg.rows[i].Instance] = &instanceSlot{op: cfg.newGate(), row: cfg.rows[i]}
	}
	return &Host{o: o, app: app, timeout: cfg.timeout, lockFn: cfg.lockFn, closing: closer, slots: slots}, nil
}

func startAllRows(ctx context.Context, h *Host, rows []Row, prepared map[string]*preparedFile) error {
	for i := range rows {
		name := rows[i].Instance
		prep := prepared[name]
		delete(prepared, name)
		if err := startRowChild(ctx, h, h.slots[name], prep); err != nil {
			return err
		}
	}
	return nil
}

type publishSlot struct {
	slot  *instanceSlot
	child *inject.Container
	prep  *preparedFile
}

func startRowChild(ctx context.Context, h *Host, slot *instanceSlot, prep *preparedFile) error {
	if slot.row.local != nil {
		slot.row.local.stage(prep)
		defer slot.row.local.releaseUnclaimed()
	}
	child, err := h.app.NewChild(ctx, slot.row.Instance, h.o.NewModule(), slot.row.Module)
	if err != nil {
		if hasFailedChild(h.app, slot.row.Instance) {
			return nil
		}
		return fmt.Errorf("start instance %q: %w", slot.row.Instance, err)
	}
	return openAndPublishSlot(h, publishSlot{slot: slot, child: child, prep: prep})
}

func openAndPublishSlot(h *Host, pub publishSlot) error {
	handle, err := inject.Open[notes.Notes](pub.child)
	if err != nil {
		finalErr, overrunErr := settleContainerClose(pub.child)
		return errors.Join(fmt.Errorf("open instance %q handle: %w", pub.slot.row.Instance, err), finalErr, overrunErr)
	}
	h.mu.Lock()
	pub.slot.child = pub.child
	pub.slot.handle = handle
	if pub.prep != nil {
		pub.slot.liveInfo = pub.prep.info
	}
	h.mu.Unlock()
	return nil
}

func hasFailedChild(app *inject.Container, instance string) bool {
	for _, child := range app.Children() {
		if child.Name() == instance && child.State() == inject.StateFailed {
			return true
		}
	}
	return false
}

// Stop closes one instance.
func (h *Host) Stop(ctx context.Context, instance string) error {
	if ctx == nil {
		return fmt.Errorf("stop %q: context: %w", instance, ErrNilComponent)
	}
	slot := lookupSlot(h, instance)
	if slot == nil {
		return fmt.Errorf("there is no running instance %q", instance)
	}
	if err := slot.op.Acquire(ctx); err != nil {
		return fmt.Errorf("stop %q: %w", instance, err)
	}
	defer slot.op.Release()
	child := readSlotChild(h, slot)
	if child == nil {
		return fmt.Errorf("there is no running instance %q", instance)
	}
	settled, err := closeChildBounded(ctx, child)
	if settled {
		clearSlot(h, slot)
	}
	return err
}

// Restart closes one instance and starts a replacement only after the previous child closes cleanly.
func (h *Host) Restart(ctx context.Context, instance string) error {
	if ctx == nil {
		return fmt.Errorf("restart %q: context: %w", instance, ErrNilComponent)
	}
	slot := lookupSlot(h, instance)
	if slot == nil {
		return fmt.Errorf("there is no instance %q", instance)
	}
	if err := slot.op.Acquire(ctx); err != nil {
		return fmt.Errorf("restart %q: %w", instance, err)
	}
	defer slot.op.Release()
	if h.closing.closed.Load() {
		return fmt.Errorf("restart %q: host is closing: %w", instance, inject.ErrUnavailable)
	}
	if err := stopForRestart(ctx, h, slot); err != nil {
		return err
	}
	return startReplacement(ctx, h, slot)
}

func stopForRestart(ctx context.Context, h *Host, slot *instanceSlot) error {
	child := readSlotChild(h, slot)
	if child == nil {
		return nil
	}
	settled, err := closeChildBounded(ctx, child)
	if settled {
		clearSlot(h, slot)
	}
	if err != nil {
		return fmt.Errorf("restart %q: stop failed: %w", slot.row.Instance, err)
	}
	return nil
}

func startReplacement(ctx context.Context, h *Host, slot *instanceSlot) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("restart %q: %w", slot.row.Instance, err)
	}
	prep, err := prepareRestartLocal(h, slot)
	if err != nil {
		return err
	}
	if slot.row.local != nil {
		slot.row.local.stage(prep)
		defer slot.row.local.releaseUnclaimed()
	}
	child, err := h.app.NewChild(ctx, slot.row.Instance, h.o.NewModule(), slot.row.Module)
	if err != nil {
		return fmt.Errorf("restart %q: %w", slot.row.Instance, err)
	}
	return openAndPublishSlot(h, publishSlot{slot: slot, child: child, prep: prep})
}

func prepareRestartLocal(h *Host, slot *instanceSlot) (*preparedFile, error) {
	if slot.row.local == nil {
		return nil, nil
	}
	file, openErr := os.OpenFile(slot.row.local.path, os.O_CREATE|os.O_RDWR, journalFileMode)
	if openErr != nil {
		return &preparedFile{openErr: openErr}, nil
	}
	return verifyAndLockRestartFile(h, slot, file)
}

func verifyAndLockRestartFile(h *Host, slot *instanceSlot, file *os.File) (*preparedFile, error) {
	info, statErr := file.Stat()
	if statErr != nil {
		return nil, errors.Join(fmt.Errorf("restart %q: stat %q: %w", slot.row.Instance, slot.row.local.path, statErr), file.Close())
	}
	if peer, ok := findLiveAlias(h, slot.row.Instance, info); ok {
		return nil, errors.Join(fmt.Errorf(
			"restart %q: file %q aliases live instance %q: %w; use distinct files or wait for the other writer to close",
			slot.row.Instance, slot.row.local.path, peer, ErrFileConflict,
		), file.Close())
	}
	if lockErr := h.lockFn(file); lockErr != nil {
		return nil, errors.Join(fmt.Errorf(
			"restart %q (%q): %w: %w; use distinct files or close other writers",
			slot.row.Instance, slot.row.local.path, ErrFileConflict, lockErr,
		), file.Close())
	}
	return &preparedFile{file: file, info: info}, nil
}

func findLiveAlias(h *Host, self string, info os.FileInfo) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for name, slot := range h.slots {
		if name != self && slot.liveInfo != nil && os.SameFile(slot.liveInfo, info) {
			return name, true
		}
	}
	return "", false
}

func lookupSlot(h *Host, instance string) *instanceSlot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.slots[instance]
}

func readSlotChild(h *Host, slot *instanceSlot) *inject.Container {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slot.child
}

func clearSlot(h *Host, slot *instanceSlot) {
	h.mu.Lock()
	slot.child = nil
	slot.handle = nil
	slot.liveInfo = nil
	h.mu.Unlock()
}

// Close initiates one owned shutdown and waits up to ctx or the close timeout.
func (h *Host) Close(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("close host: context: %w", ErrNilComponent)
	}
	h.closing.begin(h.app, h.o)
	return h.closing.wait(ctx, h.app.Name(), h.timeout)
}

func settleContainerClose(target closeSettler) (error, error) {
	var overrunErr error
	for {
		err := target.Close(context.Background())
		if !errors.Is(err, inject.ErrNotStopped) {
			return err, overrunErr
		}
		if target.State() != inject.StateClosing {
			finalErr := target.Close(context.Background())
			if overrunErr == nil && !errors.Is(finalErr, inject.ErrNotStopped) {
				overrunErr = err
			}
			return finalErr, overrunErr
		}
		if overrunErr == nil {
			overrunErr = err
		}
	}
}

func closeChildBounded(ctx context.Context, child closeSettler) (bool, error) {
	err := child.Close(ctx)
	if !errors.Is(err, inject.ErrNotStopped) {
		return true, err
	}
	if child.State() != inject.StateClosing {
		finalErr := child.Close(context.Background())
		if !errors.Is(finalErr, inject.ErrNotStopped) {
			return true, errors.Join(finalErr, err)
		}
		return true, finalErr
	}
	return false, err
}

type closeOutcomes struct {
	finalErr   error
	overrunErr error
	obsErr     error
	root       rootOutcome
}

func combineCloseErrors(out closeOutcomes) error {
	overrun := out.overrunErr
	var rootExtra error
	switch {
	case !out.root.cmdReturned:
		rootExtra = out.root.err
	case errors.Is(out.root.err, inject.ErrNotStopped):
		if overrun == nil {
			overrun = out.root.err
		}
	case out.finalErr == nil:
		rootExtra = out.root.err
	}
	return errors.Join(out.finalErr, overrun, rootExtra, out.root.panicErr, out.obsErr)
}

// Metrics returns the numbers, those of closed instances included.
func (h *Host) Metrics() []observe.Sample { return h.o.Metrics(h.app) }

// Health returns the health of one instance.
func Health(host *Host, instance string) observe.Node {
	for _, node := range host.o.View(host.app).Children {
		if node.Name == instance {
			return node
		}
	}
	return observe.Node{Name: instance, State: observe.Unknown}
}
