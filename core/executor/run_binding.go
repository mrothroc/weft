package executor

import "time"

// RunBinding is the immutable identity of one run's authenticated acquisition.
// Admission supplies run facts; acquisition supplies Attempt and Lease.
// Its zero value is unresolved and cannot admit execution or a new sink write.
// A populated value is evidence to validate against authority, not authority
// by itself. Lease contains a bearer token and is private protocol data.
type RunBinding struct {
	// RunID is the opaque ID minted once by dispatch admission. Replays of the
	// same admission reuse it. It is independent of execution correlations,
	// retry counters and the acquisition reference.
	RunID string `json:"run_id"`

	// ProviderAdmissionKey is the opaque accepted provider key, copied with RunID
	// before acquisition capture. It is absent on older pool grants and ad hoc
	// bindings. It is evidence, never permission or a recomputable operation key.
	ProviderAdmissionKey string `json:"provider_admission_key,omitempty"`

	// Attempt is the one-based acquisition epoch allocated by the authority
	// when it binds an authenticated grant. Pre-grant refusal consumes none.
	// Reacquisition advances it; renewal and same-grant reconnection retain it.
	// Zero is unresolved. It is never calculated from Lease.Generation.
	Attempt uint64 `json:"attempt"`

	// DispatchedAt is the UTC time of the admission's first submission request,
	// stamped by dispatch and preserved across retries and acquisitions.
	// A zero time is unresolved; it is not execution start or queue creation.
	DispatchedAt time.Time `json:"dispatched_at"`

	// Placement is the admission's resolved placement, preserved on replay.
	// Pool admission supplies "pool". Empty is unresolved.
	Placement string `json:"placement"`

	// PredecessorRunID is an authoritative prior run followed by this new run.
	// Empty means no predecessor is known, including legacy history. It is
	// never synthesized from an entity reference or execution correlation.
	PredecessorRunID string `json:"predecessor_run_id,omitempty"`

	// Lease is the exact token and opaque generation bound to RunID/Attempt.
	// Both fields are required. Renewal preserves the pair; a new acquisition
	// supplies a new pair and next Attempt. Never publish or log its token.
	Lease LeaseRef `json:"lease"`
}

// Equal compares run identity by instant; == also compares monotonic clock data and Location pointers.
func (r RunBinding) Equal(o RunBinding) bool {
	return r.RunID == o.RunID && r.ProviderAdmissionKey == o.ProviderAdmissionKey && r.Attempt == o.Attempt && r.DispatchedAt.Equal(o.DispatchedAt) && r.Placement == o.Placement && r.PredecessorRunID == o.PredecessorRunID && r.Lease.Token == o.Lease.Token && r.Lease.Generation == o.Lease.Generation
}
