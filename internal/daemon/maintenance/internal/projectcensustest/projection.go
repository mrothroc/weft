package projectcensustest

import (
	"context"
	"fmt"
	"os"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensus"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

// CheckScopedProjectQuiescenceForTest projects a verified fixture tree before the real classifier.
func CheckScopedProjectQuiescenceForTest(ctx context.Context, request projectcensus.ProjectCensusRequest, capture func(context.Context) (procidentity.IndependentTable, error), required []procidentity.NativeProcess) error {
	if request.Coordinator.Process.PID != os.Getpid() || request.Executables == nil || len(request.Launches) != 0 {
		return fmt.Errorf("%w; scoped entry guard: coordinatorPID=%d currentPID=%d executablesNil=%v launches=%d", projectcensus.Unproven(), request.Coordinator.Process.PID, os.Getpid(), request.Executables == nil, len(request.Launches))
	}
	detail := "capture not entered"
	result := projectcensus.CheckWithCapture(ctx, request, func(ctx context.Context) (procidentity.IndependentTable, error) {
		table, err := capture(ctx)
		if err != nil {
			detail = fmt.Sprintf("capture native table failed: %v", err)
			return table, err
		}
		projected, err := ScopeNativeTable(table, request.Coordinator, required)
		if err != nil {
			detail = fmt.Sprintf("projection failed: %v; requestHost=%+v tableHost=%+v", err, request.Host, table.Host)
		} else {
			detail = fmt.Sprintf("capture/projection succeeded; hostMatch=%v source=%q root=%q coordinator=%+v required=%+v selected=%+v", request.Host == table.Host, request.SourceIdentity, request.ProjectRoot, request.Coordinator, required, projected.Processes)
		}
		return projected, err
	})
	if result != nil {
		return fmt.Errorf("%w; test scoped capture: %s", result, detail)
	}
	return nil
}
func ScopeNativeTable(table procidentity.IndependentTable, coordinator procidentity.NativeProcess, required []procidentity.NativeProcess) (procidentity.IndependentTable, error) {
	byPID := map[int][]procidentity.NativeProcess{}
	for _, row := range table.Processes {
		byPID[row.Process.PID] = append(byPID[row.Process.PID], row)
	}
	connected := map[int]bool{coordinator.Process.PID: true}
	for changed := true; changed; {
		changed = false
		for _, row := range table.Processes {
			if connected[row.Process.ParentPID] && !connected[row.Process.PID] {
				connected[row.Process.PID] = true
				changed = true
			}
		}
	}
	sameAnchor := func(a, b procidentity.NativeProcess) bool {
		return a.Process.PID == b.Process.PID && a.Process.Birth == b.Process.Birth && a.UID == b.UID && a.Process.ParentPID == b.Process.ParentPID && a.Process.Group == b.Process.Group && !b.Process.Zombie
	}
	self := byPID[coordinator.Process.PID]
	if len(self) != 1 || !sameAnchor(coordinator, self[0]) || coordinator.Identity != self[0].Identity || self[0].ReadError != nil {
		return table, fmt.Errorf("rule 2: coordinator anchor changed pid=%d expected=%+v observed=%+v", coordinator.Process.PID, coordinator, self)
	}
	for _, anchor := range required {
		rows := byPID[anchor.Process.PID]
		if len(rows) != 1 || !sameAnchor(anchor, rows[0]) {
			return table, fmt.Errorf("rule 4: required fixture anchor changed pid=%d expected=%+v observed=%+v", anchor.Process.PID, anchor, rows)
		}
		seen := map[int]bool{}
		pid := anchor.Process.PID
		for pid != coordinator.Process.PID {
			rows = byPID[pid]
			if seen[pid] || len(rows) != 1 {
				return table, fmt.Errorf("rule 4/5: required fixture ancestry incomplete pid=%d", anchor.Process.PID)
			}
			seen[pid] = true
			pid = rows[0].Process.ParentPID
		}
		if !connected[anchor.Process.PID] {
			return table, fmt.Errorf("rule 4/5: required fixture ancestry incomplete pid=%d", anchor.Process.PID)
		}
	}
	topology := []execproc.ProcessIdentity{}
	for pid := range connected {
		rows := byPID[pid]
		if len(rows) != 1 {
			return table, fmt.Errorf("rule 3/5: ambiguous connected row pid=%d", pid)
		}
		row := rows[0]
		born, err := timefmt.Parse(row.Process.Birth)
		if pid <= 0 || err != nil || born.IsZero() || row.Process.Group <= 0 {
			return table, fmt.Errorf("rule 5: malformed connected row pid=%d", pid)
		}
		if parent := byPID[row.Process.ParentPID]; connected[row.Process.ParentPID] {
			if len(parent) != 1 {
				return table, fmt.Errorf("rule 3/5: ambiguous connected parent pid=%d", pid)
			}
			parentBirth, e := timefmt.Parse(parent[0].Process.Birth)
			if e != nil || born.Before(parentBirth) {
				return table, fmt.Errorf("rule 5: connected birth/topology contradiction pid=%d", pid)
			}
		}
		seen := map[int]bool{}
		current := pid
		for connected[current] {
			if seen[current] {
				return table, fmt.Errorf("rule 5: connected topology cycle pid=%d", pid)
			}
			seen[current] = true
			current = byPID[current][0].Process.ParentPID
		}
		topology = append(topology, row.Process)
	}
	verified, err := procidentity.VerifiedCensusAncestry([]execproc.ProcessIdentity{coordinator.Process}, topology)
	if err != nil {
		return table, fmt.Errorf("rule 5: verified ancestry failed: %w", err)
	}
	out := table
	out.Processes = nil
	for _, row := range table.Processes {
		if verified[row.Process.PID] {
			out.Processes = append(out.Processes, row)
		}
	}
	for _, anchor := range required {
		if !verified[anchor.Process.PID] {
			return table, fmt.Errorf("rule 4/5: required fixture ancestry incomplete pid=%d", anchor.Process.PID)
		}
	}
	return out, nil
}
