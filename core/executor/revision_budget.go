package executor

import "sync"

// RevisionBudget owns rejection-induced engine rerun credits for one acquisition.
// Forward work and transport retries do not admit a rerun through this owner.
//
// Contract: the budget is lease-wide, where a lease is one acquisition: renewal
// keeps the counter and a new acquisition starts a fresh one. Both
// RunnerRuntime and WorkflowRunner charge this one counter for every admitted
// rejection-driven rerun, from a work gate or an auto-gate rewind, across all
// stages. First executions of forward stages and gate or engine transport
// retries are free. A rerun needed without credit escalates BUDGET_EXHAUSTED,
// which ends the acquisition.
type RevisionBudget struct {
	mu    sync.Mutex
	limit int
	used  int
}

// NewRevisionBudget creates an unused allowance with a nonnegative effective limit.
func NewRevisionBudget(limit int) *RevisionBudget {
	return &RevisionBudget{limit: max(0, limit)}
}

// Limit returns the effective number of extra executions allowed.
func (b *RevisionBudget) Limit() int { return b.limit }

// Used returns the number of admitted rejection-induced reruns.
func (b *RevisionBudget) Used() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// CanRerun reports availability without consuming a credit.
func (b *RevisionBudget) CanRerun() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used < b.limit
}

// TryAdmitRerun consumes one credit when an extra execution is ready to start.
// A denied admission leaves the allowance unchanged.
func (b *RevisionBudget) TryAdmitRerun() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used >= b.limit {
		return false
	}
	b.used++
	return true
}

// RerunAdmissible reports whether an acquisition bound by contract could still
// admit a rerun after admitted earlier ones. Admission planning uses it to bound
// revision continuations without constructing a second budget owner.
func RerunAdmissible(contract TaskContract, admitted int) bool {
	return admitted < max(0, contract.RevisionBudget)
}
