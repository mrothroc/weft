package procidentity

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"time"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

// NativeProcess binds an executable capture to the same native topology birth.
type NativeProcess struct {
	Process  execproc.ProcessIdentity
	Identity Identity
	// Argv0 is advisory refusal-only data bound to the same native observation.
	Argv0 string `json:"-"`
	// UID is the native effective owner; -1 means ownership was not readable.
	UID int64
	// ReadError retains a present but unreadable row for the host classifier.
	ReadError error
}

// IndependentTable is a fresh full native table, never a scoped or periodic view.
// Host binds the table to a machine, boot and native visibility domain.
type IndependentTable struct {
	OperatorUID int64
	Host        public.ProcessHostIdentity
	Processes   []NativeProcess
	deadline    time.Time
}

// CaptureIndependentTable deliberately discards observation scopes and injected
// periodic probes. Cancellation/deadlines propagate, but no context value can
// narrow this read. Unreadability is not absence. No process is signalled.
func CaptureIndependentTable(parent context.Context) (out IndependentTable, err error) {
	ctx, cancel := independentInspectionContext(parent)
	defer cancel()
	out.deadline, _ = ctx.Deadline()
	if err = parent.Err(); err != nil {
		return out, err
	}
	out.Host, err = ProcessHostIdentity(ctx)
	if err != nil {
		return IndependentTable{}, err
	}
	if err = independentView(ctx); err != nil {
		return IndependentTable{}, err
	}
	out.OperatorUID = int64(os.Geteuid())
	rows, read, err := independentReadPlan(ctx)
	if err != nil {
		return IndependentTable{}, err
	}
	out.Processes, err = independentRows(ctx, rows, read, independentExistence)
	if err != nil {
		return IndependentTable{}, err
	}

	host, e := ProcessHostIdentity(ctx)
	if e != nil {
		return IndependentTable{}, e
	}
	if host != out.Host || out.OperatorUID != int64(os.Geteuid()) {
		return IndependentTable{}, &ReadError{Op: "independent census host changed", Err: ErrProcessUnverifiable}
	}
	return out, nil
}

// PendingExec reports a coherent first-exec state from a retained census row.
// Additional read, topology or existence errors leave the row unverifiable.
func (row NativeProcess) PendingExec() bool {
	return row.pendingExecState() != nil
}

func (row NativeProcess) pendingExecState() *ProcessStateError {
	read, ok := row.ReadError.(*ReadError)
	if !ok || row.Process.PID <= 1 || read.PID != row.Process.PID || row.UID < 0 || row.Process.Zombie {
		return nil
	}
	joined, ok := read.Err.(interface{ Unwrap() []error })
	if !ok {
		return nil
	}
	causes := joined.Unwrap()
	if len(causes) != 2 || causes[0] != ErrProcessUnverifiable {
		return nil
	}
	state, ok := causes[1].(*ProcessStateError)
	if !ok || state.Kind != ErrProcessNotExec || state.Cause != nil || state.PID != row.Process.PID ||
		state.Identity.StartedAt.IsZero() || timefmt.Format(state.Identity.StartedAt) != row.Process.Birth {
		return nil
	}
	return state
}

// ResolvePreExec uses the remaining inspection time on platforms that
// support exec notifications. An unresolved row retains its error.
func (table IndependentTable) ResolvePreExec(ctx context.Context, row NativeProcess) (Identity, string, error) {
	if !row.PendingExec() || row.UID != table.OperatorUID {
		return Identity{}, "", ErrProcessUnverifiable
	}
	if !table.deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, table.deadline)
		defer cancel()
	}
	if _, ok := ctx.Deadline(); !ok {
		return Identity{}, "", ErrProcessUnverifiable
	}
	if err := ctx.Err(); err != nil {
		return Identity{}, "", err
	}
	identity, argv0, err := resolveIndependentExec(ctx, row)
	if ctx.Err() != nil {
		return Identity{}, "", ctx.Err()
	}
	return identity, argv0, err
}

// SettleExit waits, within the remaining inspection time, for a process read
// as exiting to finish. Only the kernel's own answer settles it: ErrProcessExited
// or ErrProcessGone. A bound that expires first, any other failure, and a live
// process at that PID leave the row unverifiable; a changed birth proves nothing.
func (table IndependentTable) SettleExit(ctx context.Context, row NativeProcess) error {
	return table.settleExit(ctx, row, Capture)
}

func (table IndependentTable) settleExit(ctx context.Context, row NativeProcess, capture func(context.Context, int) (Identity, error)) error {
	if row.Process.PID <= 1 || row.UID != table.OperatorUID {
		return ErrProcessUnverifiable
	}
	if !table.deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, table.deadline)
		defer cancel()
	}
	if _, ok := ctx.Deadline(); !ok {
		return ErrProcessUnverifiable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := capture(ctx, row.Process.PID)
	switch {
	case errors.Is(err, ErrProcessGone) || errors.Is(err, ErrProcessExited):
		return err
	case err == nil:
		return ErrProcessUnverifiable
	}
	return err
}

// independentRows keeps unreadability as evidence. Only the existing independent
// existence owner may discharge a failed row; errno itself never means absence.
func independentRows(ctx context.Context, rows []execproc.ProcessIdentity, read func(context.Context, execproc.ProcessIdentity) NativeProcess, exists func(int) error) ([]NativeProcess, error) {
	var result []NativeProcess
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		observed := read(ctx, row)
		if observed.ReadError != nil {
			observed.ReadError = censusReadError(row.PID, observed.ReadError, exists)
			if errors.Is(observed.ReadError, ErrProcessGone) {
				continue
			}
		}
		result = append(result, observed)
	}
	return result, nil
}

// Keep a finite inspection bound even when the caller supplied no deadline.
const independentTableTimeout = 5 * time.Second

func independentView(ctx context.Context) error {
	switch runtime.GOOS {
	case "darwin":
		return ctx.Err()
	case "linux":
		complete, err := readProcViewComplete(ctx, os.ReadFile)
		if err != nil {
			return err
		}
		if !complete {
			return &ReadError{Op: "independent full proc view", Err: ErrProcessUnverifiable}
		}
		return nil
	default:
		return ErrUnsupported
	}
}

func independentInspectionContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), independentTableTimeout)
	stop := context.AfterFunc(parent, cancel)
	if parent.Err() != nil {
		cancel()
	}
	if deadline, ok := parent.Deadline(); ok {
		child, end := context.WithDeadline(ctx, deadline)
		return child, func() { end(); stop(); cancel() }
	}
	return ctx, func() { stop(); cancel() }
}

// independentCapturePlan preserves the full native prefix, including row errors
// and OS ownership. It never runs the drain census's fail-fast/scoped projection.
func independentCapturePlan(seeds []NativeProcess, capture func(context.Context, execproc.ProcessIdentity) NativeProcess) ([]execproc.ProcessIdentity, func(context.Context, execproc.ProcessIdentity) NativeProcess) {
	return independentCapturePlanForUID(seeds, capture, int64(os.Geteuid()))
}
func independentCapturePlanForUID(seeds []NativeProcess, capture func(context.Context, execproc.ProcessIdentity) NativeProcess, operatorUID int64) ([]execproc.ProcessIdentity, func(context.Context, execproc.ProcessIdentity) NativeProcess) {
	rows := make([]execproc.ProcessIdentity, 0, len(seeds))
	byPID := make(map[int]NativeProcess, len(seeds))
	for _, seed := range seeds {
		rows = append(rows, seed.Process)
		byPID[seed.Process.PID] = seed
	}
	return rows, func(ctx context.Context, row execproc.ProcessIdentity) NativeProcess {
		seed := byPID[row.PID]
		// Other-user ownership is already present in the cheap native row.
		// Leave optional details unread; the classifier owns the foreign decision.
		if seed.ReadError != nil || seed.UID >= 0 && seed.UID != operatorUID {
			seed.Argv0 = ""
			return seed
		}
		observed := capture(ctx, row)
		if observed.UID >= 0 && observed.UID != seed.UID {
			observed.ReadError = errors.Join(observed.ReadError, ErrProcessUnverifiable)
		}
		observed.UID = seed.UID
		if observed.ReadError != nil {
			observed.Argv0 = ""
		}
		return observed
	}
}

// independentArgv0 consumes the already captured NUL-delimited vector. It does
// not read another snapshot, normalize paths or alter process identity.
func independentArgv0(raw []byte) (string, error) {
	if len(raw) == 0 || raw[len(raw)-1] != 0 {
		return "", ErrProcessUnverifiable
	}
	end := bytes.IndexByte(raw, 0)
	if end <= 0 {
		return "", ErrProcessUnverifiable
	}
	return string(raw[:end]), nil
}
