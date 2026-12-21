package execproc

import "errors"

// ErrRecoveryBirthConflict reports retained identity uncertainty with no
// observed live obstruction. It never establishes drain or authorizes reuse.
var ErrRecoveryBirthConflict = errors.New("recovery identity uncertainty")

// RecoverProcessEvidence interprets one complete native census against durable
// final history. It neither samples nor signals, waits, or resumes execution.
func RecoverProcessEvidence(e ProcessEvidence, facts ProcessFinishFacts, rows []ProcessIdentity, sampleErr error) (ProcessEvidence, ProcessFinishFacts, error) {
	out := *copyProcessEvidence(e)
	out.DrainKnown = false
	refuse := func(reason string) (ProcessEvidence, ProcessFinishFacts, error) {
		out.Reason = reason
		return out, facts, errors.New(reason)
	}
	if e.Nonce == "" || facts.Uncertainty != "none" && facts.Uncertainty != "snapshot_unavailable" && facts.Uncertainty != "sticky" || facts.Uncertainty == "none" && facts.OutageCount != 0 || facts.Uncertainty == "snapshot_unavailable" && facts.OutageCount == 0 {
		facts.Uncertainty = "sticky"
		return refuse("missing or invalid final process history")
	}
	if facts.Uncertainty == "sticky" {
		return refuse("sticky process uncertainty cannot be recovered")
	}
	if e.NotStarted {
		if e.Joined || e.Leader.PID != 0 || len(e.Owned) != 0 || facts.Uncertainty != "none" {
			facts.Uncertainty = "sticky"
			return refuse("contradictory unstarted process history")
		}
		out.DrainKnown, out.Reason = true, ""
		return out, facts, nil
	}
	if !e.Joined || e.Leader.PID <= 1 || e.Leader.Group <= 0 || e.Leader.Birth == "" || e.Leader.Nonce != e.Nonce {
		facts.Uncertainty = "sticky"
		return refuse("process launch has no durable joined leader")
	}
	tracked := &observedCommand{nonce: e.Nonce, leader: e.Leader, owned: make(map[int]ProcessIdentity), outages: facts.OutageCount}
	for _, id := range e.Owned {
		if id.PID <= 1 || id.Group <= 0 || id.Birth == "" || id.Nonce != e.Nonce {
			facts.Uncertainty = "sticky"
			return refuse("invalid retained process identity")
		}
		if _, duplicate := tracked.owned[id.PID]; duplicate {
			facts.Uncertainty = "sticky"
			return refuse("duplicate retained process identity")
		}
		tracked.owned[id.PID] = id
	}
	if anchor, ok := tracked.owned[e.Leader.PID]; !ok || anchor.Birth != e.Leader.Birth || anchor.Group != e.Leader.Group {
		facts.Uncertainty = "sticky"
		return refuse("missing retained leader anchor")
	}
	if sampleErr != nil {
		tracked.recordSampleFailure("recovery_sample", sampleErr)
		facts = tracked.finishFacts()
		return refuse("recovery census unavailable")
	}
	seen := make(map[int]bool, len(rows))
	for _, row := range rows {
		if row.PID <= 0 || row.Birth == "" || row.Group <= 0 || seen[row.PID] {
			facts.Uncertainty = "sticky"
			return refuse("incoherent recovery census")
		}
		seen[row.PID] = true
	}
	// The same absence/parent-chain rules apply as at join. Original group
	// membership obstructs proof but never adopts an unrelated process.
	tracked.mu.Lock()
	tracked.retireAbsent(rows)
	tracked.recordDescendants(rows)
	tracked.mu.Unlock()
	_, live, unknown := tracked.liveProcesses(rows)
	out.Owned = tracked.ownedSnapshot()
	facts = tracked.finishFacts()
	if unknown && len(live) == 0 {
		out.Reason = ErrRecoveryBirthConflict.Error()
		return out, facts, ErrRecoveryBirthConflict
	}
	if unknown {
		return refuse("recovery identity uncertainty")
	}
	if len(live) != 0 || len(out.Owned) != 1 {
		return refuse("recovery process obligations remain")
	}
	out.DrainKnown = true
	out.Reason = tracked.diagnosticReason("", true, out.InitialSample, out.PostJoinSample)
	return out, facts, nil
}
