//go:build darwin || linux

package procidentity

import (
	"context"

	"wefthq.dev/weft/core/execproc"
)

var _ execproc.ProcessIdentityAbsenceProbe = ExecutionProbe{}

// Absent reports definitively-gone evidence for one exact PID using the POSIX
// existence probe. A not-yet-reaped zombie or a reused PID is still present,
// and any probe error is never absence, so an observation entry is never
// reclaimed on a read failure. Absence of the leader never proves a descendant
// drain.
func (ExecutionProbe) Absent(ctx context.Context, id execproc.ProcessIdentity) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if id.PID <= 1 || id.PID > 1<<31-1 || id.Birth == "" {
		return false, &ReadError{PID: id.PID, Op: "absence identity", Err: ErrProcessUnverifiable}
	}
	return processGone(id.PID), nil
}
