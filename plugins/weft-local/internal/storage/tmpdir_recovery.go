package storage

import (
	"context"
	"errors"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

var (
	// ErrTmpdirRecoveryConflict refuses a discard whose listed fence, row
	// eligibility or operation intent no longer matches. Nothing was written.
	ErrTmpdirRecoveryConflict = errors.New("held tmpdir recovery row or operation changed")
	// ErrTmpdirRecoveryProcessHeld refuses a discard while the row's
	// process-capacity hold is still held; release that hold first.
	ErrTmpdirRecoveryProcessHeld = errors.New("held tmpdir recovery row still has a process-capacity hold")
)

// TmpdirRecoveryDiscarder is the sole audited operator transition out of a held
// built-in tmpdir recovery row. Its caller owns commit; the row, the task
// custody release and the audit commit or roll back together.
type TmpdirRecoveryDiscarder interface {
	DiscardTmpdirRecoveryHold(context.Context, public.WorkspaceRecoveryDiscardHeldParams, string, func() time.Time, SchedulerDispatchRelease) (public.WorkspaceRecoveryDiscardHeldResult, error)
}
