package execproc

import "slices"

// ProcessObservationError preserves an uncertain launch, drain proof or persistence cause.
// It never changes process ownership, recovery eligibility or signal authority.
type ProcessObservationError struct {
	Reason string
	Err    error

	Evidence *ProcessEvidence `json:"-"`

	InitialSample  *InitialSampleDiagnostic `json:"initial_sample,omitempty"`
	PostJoinSample *CensusSampleDiagnostic  `json:"post_join_sample,omitempty"`
}

func (e *ProcessObservationError) Error() string { return e.Err.Error() }
func (e *ProcessObservationError) Unwrap() error { return e.Err }

// copyProcessEvidence isolates returned evidence from observer callbacks.
func copyProcessEvidence(e ProcessEvidence) *ProcessEvidence {
	e.Owned = slices.Clone(e.Owned)
	e.InitialSample = copySampleDiagnostic(e.InitialSample)
	e.PostJoinSample = copySampleDiagnostic(e.PostJoinSample)
	return &e
}

func copySampleDiagnostic(sample *CensusSampleDiagnostic) *CensusSampleDiagnostic {
	d := copyObservationValue(sample)
	if d != nil {
		d.Probe = copyObservationValue(d.Probe)
		d.WallToDeadlineNS = copyObservationValue(d.WallToDeadlineNS)
		d.GoroutineStartLatencyNS = copyObservationValue(d.GoroutineStartLatencyNS)
		d.CensusEnterNS = copyObservationValue(d.CensusEnterNS)
		d.CensusExitNS = copyObservationValue(d.CensusExitNS)
		d.RetryCount = copyObservationValue(d.RetryCount)
		d.ReturnedAfterDeadline = copyObservationValue(d.ReturnedAfterDeadline)
	}
	return d
}
func copyObservationValue[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
