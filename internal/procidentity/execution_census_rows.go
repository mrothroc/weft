package procidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

// Linux USER_HZ is the fixed userspace tick ABI, independent of CONFIG_HZ.
const userHZ = 100

// linuxCensusRows isolates OS reads from census interpretation for deterministic
// tests, using the same callbacks the Linux adapter supplies in production.
func linuxCensusRows(ctx context.Context, pids []int, read func(int) ([]string, error), boot func() (int64, error), exists func(int) error) ([]execproc.ProcessIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pids = censusRequiredPIDs(ctx, pids)
	btime, err := boot()
	if err != nil {
		return nil, err
	}
	var result []execproc.ProcessIdentity
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fields, err := read(pid)
		if err != nil {
			if err = censusReadError(pid, err, exists); errors.Is(err, ErrProcessGone) {
				continue
			}
			return nil, err
		}
		process, err := linuxProcessIdentity(pid, fields, btime)
		if err != nil {
			if err = censusReadError(pid, err, exists); errors.Is(err, ErrProcessGone) {
				continue
			}
			return nil, err
		}
		result = append(result, process)
	}
	return result, nil
}

func linuxProcessIdentity(pid int, fields []string, btime int64) (execproc.ProcessIdentity, error) {
	started, err := processStartFromTicks(pid, fields, btime)
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	group, err := strconv.Atoi(fields[2])
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	return execproc.ProcessIdentity{PID: pid, ParentPID: parent, Group: group, Birth: timefmt.Format(started), Zombie: fields[0] == "Z"}, nil
}

func processStartFromTicks(pid int, fields []string, btime int64) (time.Time, error) {
	if len(fields) <= 19 {
		return time.Time{}, fmt.Errorf("procidentity: stat for pid %d has too few fields", pid)
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("procidentity: parse starttime for pid %d: %w", pid, err)
	}
	const hz = userHZ
	return time.Unix(btime+ticks/hz, (ticks%hz)*int64(time.Second)/hz), nil
}

// Foreign means outside the observed group and already captured descendant
// scope. Unknown kernel topology or absence of a run scope never proves absence.
func foreignCensusRow(ctx context.Context, row execproc.ProcessIdentity) bool {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok || scope.Leader.Group <= 0 || row.Group <= 0 {
		return false
	}
	if row.Group == scope.Leader.Group || row.PID == scope.Leader.PID || row.ParentPID == scope.Leader.PID {
		return false
	}
	for _, owned := range scope.Owned {
		if row.PID == owned.PID || row.ParentPID == owned.PID {
			return false
		}
	}
	return true
}

// validCensusScope refuses a scope whose leader or any owned entry is not a
// real process identity. A pid or group of zero names no process, so it can
// never authorize adopting the whole system as owned.
func validCensusScope(scope execproc.ProcessCensusScope) error {
	if scope.Leader.PID <= 0 || scope.Leader.Group <= 0 {
		return fmt.Errorf("procidentity: census scope leader pid %d group %d: %w", scope.Leader.PID, scope.Leader.Group, ErrProcessUnverifiable)
	}
	for _, owned := range scope.Owned {
		if owned.PID <= 0 {
			return fmt.Errorf("procidentity: census scope owned pid %d: %w", owned.PID, ErrProcessUnverifiable)
		}
	}
	return nil
}

func censusDescendantScope(ctx context.Context, rows []execproc.ProcessIdentity) (context.Context, error) {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return ctx, nil
	}
	if err := validCensusScope(scope); err != nil {
		return ctx, err
	}
	owned := map[int]bool{scope.Leader.PID: true}
	for _, p := range scope.Owned {
		owned[p.PID] = true
	}
	scope.Owned = append(scope.Owned, expandCensusParents(owned, rows, scope.Leader.Group)...)

	return execproc.WithProcessCensusScope(ctx, scope), nil
}

// A hidden /proc entry for an already captured PID must still be read. Directory
// enumeration alone is never proof that an owned identity has disappeared.
func censusRequiredPIDs(ctx context.Context, pids []int) []int {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return pids
	}
	result := append([]int(nil), pids...)
	seen := make(map[int]bool, len(result))
	for _, pid := range result {
		seen[pid] = true
	}
	required := append([]execproc.ProcessIdentity{scope.Leader}, scope.Owned...)
	for _, p := range required {
		if p.PID > 0 && !seen[p.PID] {
			result = append(result, p.PID)
			seen[p.PID] = true
		}
	}
	return result
}

// An empty visible live group is not a drain proof when the kernel still knows
// that group. Keep the conservative default for callers without a visibility proof.
func scopedGroupVisibility(ctx context.Context, rows []execproc.ProcessIdentity, exists func(int) error) error {
	return scopedGroupVisibilityWithProcView(ctx, rows, exists, nil)
}

func scopedGroupVisibilityWithProcView(ctx context.Context, rows []execproc.ProcessIdentity, exists func(int) error, visibility func(context.Context) (bool, error)) error {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return nil
	}
	if err := validCensusScope(scope); err != nil {
		return err
	}
	zombieVisible := false
	for _, p := range rows {
		if p.Group == scope.Leader.Group {
			if !p.Zombie {
				return nil
			}
			zombieVisible = true
		}
	}
	if exists == nil {
		return fmt.Errorf("procidentity: group %d existence probe unavailable: %w", scope.Leader.Group, ErrProcessUnverifiable)
	}
	err := exists(scope.Leader.Group)
	if errors.Is(err, ErrProcessGone) {
		return nil
	}
	if err != nil {
		return err
	}
	// Linux retains a zombie-only group until reap. Only a complete proc view
	// proves that its visible zombies do not conceal a live group member.
	if zombieVisible && visibility != nil {
		if complete, proofErr := visibility(ctx); proofErr == nil && complete {
			return nil
		}
	}
	return errors.New("owned process group remains outside the visible live census")
}

// A failed row is absent only with independent existence evidence. An errno
// from the identity read itself cannot establish death (including hidepid).
func censusReadError(pid int, cause error, exists func(int) error) error {
	if errors.Is(cause, ErrProcessGone) {
		return cause
	}
	var existence error
	if exists != nil {
		existence = exists(pid)
	}
	if errors.Is(existence, ErrProcessGone) {
		return errors.Join(ErrProcessGone, cause, existence)
	}
	op := "census identity"
	if errors.Is(cause, os.ErrPermission) {
		op = "census identity access (possible hidepid)"
	}
	return &ReadError{PID: pid, Op: op, Err: errors.Join(ErrProcessUnverifiable, cause, existence)}
}

func linuxCensus(ctx context.Context, list func() ([]int, error), read func(int) ([]string, error), boot func() (int64, error), exists func(int) error) ([]execproc.ProcessIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pids, err := list()
	if err != nil {
		return nil, censusListError(err)
	}
	return linuxCensusRows(ctx, pids, read, boot, exists)
}

func linuxCaptureTopology(ctx context.Context, pid int, read func(int) ([]string, error), boot func() (int64, error), exists func(int) error) (execproc.ProcessIdentity, error) {
	rows, err := linuxCensusRows(ctx, []int{pid}, read, boot, exists)
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	for _, row := range rows {
		if row.PID == pid {
			return row, nil
		}
	}
	return execproc.ProcessIdentity{}, ErrProcessGone
}

// expandCensusParents is the shared native topology closure. Group inclusion is
// retained for scoped drain censuses; a zero group requests ancestry only.
func expandCensusParents(owned map[int]bool, rows []execproc.ProcessIdentity, group int) []execproc.ProcessIdentity {
	var added []execproc.ProcessIdentity
	for changed := true; changed; {
		changed = false
		for _, p := range rows {
			if p.PID > 0 && (group > 0 && p.Group == group || owned[p.ParentPID]) && !owned[p.PID] {
				owned[p.PID] = true
				added = append(added, p)
				changed = true
			}
		}
	}
	return added
}

// VerifiedCensusAncestry uses the same parent-chain owner as native censuses,
// without group-only inclusion. Roots must have the exact current table birth.
func VerifiedCensusAncestry(roots, rows []execproc.ProcessIdentity) (map[int]bool, error) {
	byPID := make(map[int]execproc.ProcessIdentity)
	for _, row := range rows {
		if row.PID <= 0 || row.Birth == "" {
			return nil, ErrProcessUnverifiable
		}
		if _, duplicate := byPID[row.PID]; duplicate {
			return nil, ErrProcessUnverifiable
		}
		byPID[row.PID] = row
	}
	owned := make(map[int]bool)
	for _, root := range roots {
		row, ok := byPID[root.PID]
		if !ok || root.Birth != row.Birth || root.ParentPID != row.ParentPID || root.Group != row.Group {
			return nil, ErrProcessUnverifiable
		}
		owned[root.PID] = true
	}
	expandCensusParents(owned, rows, 0)
	return owned, nil
}
