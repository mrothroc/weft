package executor

import "encoding/json"

// Action represents the type of an executor protocol message.
type Action string

const (
	ActionExecute  Action = "execute"
	ActionProgress Action = "progress"
	ActionComplete Action = "complete"
	ActionFailed   Action = "failed"
	ActionEscalate Action = "escalate"
)

// MessageEnvelope is used to peek at the action field before full deserialization.
type MessageEnvelope struct {
	Action Action `json:"action"`
}

// ExecuteRequest is sent from weft to an executor to begin work.
type ExecuteRequest struct {
	Action Action          `json:"action"`
	TaskID string          `json:"task_id"`
	Quest  json.RawMessage `json:"quest"`
}

// ProgressEvent is sent from an executor to report incremental progress.
type ProgressEvent struct {
	Action     Action `json:"action"`
	TaskID     string `json:"task_id"`
	Percentage int    `json:"percentage"`
	Message    string `json:"message"`
	Output     string `json:"output,omitempty"`
}

// TokenUsage reports token consumption from an executor run.
// Fields are optional — executors that don't track tokens leave them zero.
type TokenUsage struct {
	InputTokens  int64  `json:"input_tokens,omitempty"`
	OutputTokens int64  `json:"output_tokens,omitempty"`
	Model        string `json:"model,omitempty"`
}

// CompleteEvent is sent from an executor when a task finishes successfully.
type CompleteEvent struct {
	Action   Action      `json:"action"`
	TaskID   string      `json:"task_id"`
	Evidence []Evidence  `json:"evidence"`
	Usage    *TokenUsage `json:"usage,omitempty"`
}

// EvidenceType categorizes verification evidence.
type EvidenceType string

const (
	EvidenceTypeLog        EvidenceType = "log"
	EvidenceTypeTestResult EvidenceType = "test_result"
	EvidenceTypeFile       EvidenceType = "file"
	EvidenceTypeCommand    EvidenceType = "command"
	EvidenceTypeOutput     EvidenceType = "output" // stdout-only primary output
	EvidenceTypeLogs       EvidenceType = "logs"   // stderr/diagnostic logs
)

// Evidence represents a piece of verification evidence.
type Evidence struct {
	Type    EvidenceType `json:"type"`
	Content string       `json:"content"`
	Source  string       `json:"source"`
}

// FailedEvent is sent from an executor when a task fails.
type FailedEvent struct {
	// Err is trusted in-memory adapter evidence, never part of the external protocol.
	Err error `json:"-"`
	// SuppressFailureReport is trusted in-memory delivery bookkeeping only.
	SuppressFailureReport bool        `json:"-"`
	Action                Action      `json:"action"`
	TaskID                string      `json:"task_id"`
	Reason                string      `json:"reason"`
	AttemptCount          int         `json:"attempt_count"`
	Evidence              []Evidence  `json:"evidence,omitempty"`
	Usage                 *TokenUsage `json:"usage,omitempty"`
}

// EscalateEvent is sent from an executor when human decision is needed.
type EscalateEvent struct {
	Action       Action            `json:"action"`
	TaskID       string            `json:"task_id"`
	Question     string            `json:"question"`
	Options      []string          `json:"options"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	TargetEngine string            `json:"target_engine,omitempty"`
}
