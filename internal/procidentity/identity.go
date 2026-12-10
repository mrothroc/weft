// Package procidentity fingerprints a running process in a PID-reuse-resistant
// way so callers can tell "the process with this PID is still MY process" from
// "this PID was recycled by an unrelated process".
//
// A bare kill(pid, 0) / Signal(0) only answers "does *a* process with this PID
// exist" — after PID wraparound that can be a stranger. The fix is the classic
// (pid, start-time) identity: the kernel-reported process start time changes on
// every PID reuse, so it uniquely pins a process. This package reads that start
// time (plus the executable path, as defense in depth) cgo-free via
// golang.org/x/sys/unix on darwin and /proc on linux; other platforms return
// ErrUnsupported so a caller can render "unknown" rather than a false "alive".
//
// ExecutionProbe also supplies birth/topology evidence for observed children.
// An executed exiting/exited owned leader can retain its group for post-join
// census without becoming a successful live Probe/Capture identity. An unreadable
// census row that cannot safely be omitted returns ErrProcessUnverifiable.
//
// It is consumed by the local worker roster (`weft worker list`) and, once
// merged, by `weft worker stop` — both must verify identity before trusting or
// signalling a recorded PID.
package procidentity

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrUnsupported is returned by Probe on platforms without a start-time/exe
// implementation. Callers MUST NOT treat an unsupported probe as "alive": the
// whole point of the probe is to reject PID reuse, which we cannot rule out
// here, so the honest render is "unknown".
var ErrUnsupported = errors.New("procidentity: process identity probe unsupported on this platform")

// ErrProcessGone is wrapped into the error Probe returns when the PID has
// DEFINITIVELY no live process — a positive negative established by the POSIX
// existence probe kill(pid, 0) == ESRCH, not merely an unreadable or
// permission-denied read. It is the ONLY probe error a caller may treat as
// authorization to prune a stale record; every other error (transient read
// failure, EPERM, ErrUnsupported) must stay fail-closed because the process may
// still be alive. Test membership with errors.Is(err, ErrProcessGone).
var ErrProcessGone = errors.New("procidentity: process not found")

// ErrProcessExited is an exited, unreaped process. It is deliberately distinct
// from ErrProcessGone: it does not authorize pruning a runtime-registry entry.
var ErrProcessExited = errors.New("procidentity: process exited, pending reap")

// ErrProcessExiting identifies termination in progress, not completed shutdown.
var ErrProcessExiting = errors.New("procidentity: process is exiting")

// ErrProcessNotExec means the process has not completed its first exec. Its
// inherited arguments must not be accepted as its executed identity.
var ErrProcessNotExec = errors.New("procidentity: process has not executed")

// ErrProcessArgsUnavailable reports coherent live-process start evidence with
// currently unreadable arguments. It is uncertainty, not proof of exec or exit.
var ErrProcessArgsUnavailable = errors.New("procidentity: live process arguments unavailable")

// ErrProcessUnverifiable identifies a census row that cannot safely be omitted.
// It preserves the PID and read cause through ReadError; whole-table failures
// do not carry this classification.
var ErrProcessUnverifiable = errors.New("procidentity: process survival unverifiable")

// ErrReadError identifies unreadable, incoherent or unusable identity evidence.
// The ReadError also preserves syscall causes for errors.Is.
var ErrReadError = errors.New("procidentity: identity read failed")

// ProcessStateError carries partial kernel evidence, never a successful live
// Identity. Kind is one of the lifecycle sentinels; Cause preserves a read or
// context failure. Consumers use errors.Is/As, not message matching.
type ProcessStateError struct {
	PID         int
	Identity    Identity
	Kind        error
	Cause       error
	credentials string
}

func (e *ProcessStateError) Error() string {
	return fmt.Sprintf("procidentity: pid %d: %v", e.PID, errors.Join(e.Kind, e.Cause))
}

func (e *ProcessStateError) Unwrap() error { return errors.Join(e.Kind, e.Cause) }

// ReadError is an unreadable, incoherent or unusable identity.
// It preserves the underlying syscall/decode cause and never authorizes cleanup.
type ReadError struct {
	PID int
	Op  string
	Err error
}

func (e *ReadError) Error() string {
	return fmt.Sprintf("procidentity: %s %d: %v", e.Op, e.PID, e.Err)
}

func (e *ReadError) Unwrap() error { return e.Err }

func (e *ReadError) Is(target error) bool { return target == ErrReadError }

// Identity is the PID-reuse-resistant fingerprint of a process: the
// kernel-reported start time plus the executable path. (pid, StartedAt)
// uniquely identifies a live process because a recycled PID always gets a fresh
// start time; Exe adds a second, independent discriminator.
type Identity struct {
	// StartedAt is the wall-clock process start time as reported by the
	// kernel. It is derived identically at record time (by the spawner) and at
	// verify time (by the roster) so the two are directly comparable.
	StartedAt time.Time
	// Exe is the absolute path of the running executable. May be empty when the
	// platform could not resolve it; Matches then skips the exe discriminator.
	Exe string
}

// startTimeTolerance absorbs the small representational difference between how
// StartedAt is recorded and how it is read back. On darwin the kernel start
// time is a microsecond wall-clock stamp (effectively exact). On linux we
// reconstruct it from /proc btime + starttime-in-ticks, which quantizes to
// whole USER_HZ ticks (10ms) and can shift by a second if the boot-time base is
// re-estimated by NTP between the two reads. The window is deliberately tight:
// a false positive would require a recycled PID that ALSO started within this
// window AND runs the identical executable path — implausible for a managed
// worker pool.
const startTimeTolerance = 2 * time.Second

// Probe reads the live identity of pid from the OS. It returns ErrUnsupported
// on platforms without an implementation, and a wrapped error if the process is
// gone or its identity cannot be read.
func Probe(pid int) (Identity, error) {
	return probe(pid)
}

const captureTimeout = 5 * time.Second

// Capture waits for first exec, completed exit or coherent live arguments.
// Its application wait budget is five seconds or the shorter caller deadline;
// Darwin permits at most eight argv reads. Context cannot interrupt an in-flight
// native syscall. Other identity failures return immediately.
// Like Probe, an error never supplies a successful live identity.
func Capture(ctx context.Context, pid int) (Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	return capture(ctx, pid)
}

// Matches reports whether live is the same process as the recorded want: the
// executable paths are equal (skipped when want.Exe is empty) and the start
// times agree within startTimeTolerance. A mismatch means the PID was recycled
// and must NOT be treated as the original worker.
func (want Identity) Matches(live Identity) bool {
	if want.Exe != "" && want.Exe != live.Exe {
		return false
	}
	// Reject an unset start time outright. A zero time.Time is a malformed /
	// hand-edited entry; more importantly, comparing it via time.Sub saturates
	// to math.MinInt64 and the subsequent negation overflows back to a negative
	// value, which would spuriously satisfy the tolerance and let ANY live PID
	// masquerade as this worker. A live process never has a zero start time.
	if want.StartedAt.IsZero() || live.StartedAt.IsZero() {
		return false
	}
	// Compute |want - live| WITHOUT time.Duration subtraction so a
	// centuries-apart pair cannot overflow: order the two instants, then test
	// whether the later one falls inside [earlier, earlier+tolerance]. The
	// tolerance is tiny (2s), so earlier.Add never overflows.
	earlier, later := want.StartedAt, live.StartedAt
	if later.Before(earlier) {
		earlier, later = later, earlier
	}
	return !later.After(earlier.Add(startTimeTolerance))
}
