package executor

import (
	"context"
	"time"
)

// TerminalPayload describes the sole report in a determined outcome.
type TerminalPayload struct {
	ProcessDrain *DrainEvidence `json:"-"`
	Kind         TerminalReportKind
	Result       RunResult
	Reason       string
	Event        EscalationEvent
	// Diagnostic is the neutral projection of the frozen finalization.
	Diagnostic *FailureDiagnostic `json:",omitempty"`
}

// TerminalEntry and TerminalProgress describe the final workflow notifications.
type TerminalEntry struct{ From, State string }
type TerminalProgress struct {
	Percentage int
	Message    string
}

// TerminalNotificationFailure carries the existing notification-failure prefix.
type TerminalNotificationFailure struct{ ReasonPrefix string }

// PreparedOutcome is copied by admission before any final notification or report.
type PreparedOutcome struct {
	Binding             LeaseBinding
	Reports             []TerminalPayload
	Entry               *TerminalEntry
	Progress            *TerminalProgress
	NotificationFailure *TerminalNotificationFailure
}

// TerminalDelivery exposes a restricted reporting context and its receipt.
type TerminalDelivery interface {
	Context() context.Context
	Bind(context.Context) context.Context
	Publish(error)
}

// TerminalAdmission is implemented by the execution owner. It grants no engine,
// gate, retry, audit or provisioning permission.
type TerminalAdmission interface {
	Prepare(context.Context, PreparedOutcome, time.Time) (TerminalDelivery, error)
}

// TerminalNotificationAdmission validates the prepared alternative before submission.
type TerminalNotificationAdmission interface {
	SelectTerminalNotificationFailure(context.Context, TerminalPayload) error
}
