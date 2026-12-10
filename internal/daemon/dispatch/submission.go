package dispatch

import "errors"

// SubmissionDisposition describes queue acceptance evidence, not execution outcome.
type SubmissionDisposition string

const (
	SubmissionAccepted SubmissionDisposition = "accepted"
	SubmissionRejected SubmissionDisposition = "rejected"
	SubmissionUnknown  SubmissionDisposition = "unknown"
)

// SubmissionError preserves the cause and the adapter's acceptance evidence.
type SubmissionError struct {
	Disposition SubmissionDisposition
	Cause       error
}

func (e *SubmissionError) Error() string {
	if e.Cause == nil {
		return "submission " + string(e.Disposition)
	}
	return e.Cause.Error()
}
func (e *SubmissionError) Unwrap() error                 { return e.Cause }
func (e *SubmissionError) SubmissionDisposition() string { return string(e.Disposition) }

// ClassifySubmission treats missing or unfamiliar evidence as unknown.
// Only nil is acceptance; an error cannot assert successful acceptance.
func ClassifySubmission(err error) SubmissionDisposition {
	if err == nil {
		return SubmissionAccepted
	}
	var evidence interface{ SubmissionDisposition() string }
	if errors.As(err, &evidence) && evidence.SubmissionDisposition() == string(SubmissionRejected) {
		return SubmissionRejected
	}
	return SubmissionUnknown
}
func rejectedSubmission(err error) error {
	return &SubmissionError{Disposition: SubmissionRejected, Cause: err}
}
