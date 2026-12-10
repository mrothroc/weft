package dispatch

import "time"

type EnqueueOutcome struct {
	*AdhocDiagnostic
	SubmissionError   string                `json:"submission_error,omitempty"`
	SubmissionOutcome SubmissionDisposition `json:"submission_outcome,omitempty"`
	// AdmissionKey is the producer key, including one generated when omitted.
	AdmissionKey      string             `json:"admission_key"`
	RunID             string             `json:"run_id"`
	DispatchedAt      time.Time          `json:"dispatched_at"`
	TaskID            string             `json:"task_id"`
	Status            string             `json:"status"`
	Queue             string             `json:"queue"`
	Workflow          string             `json:"workflow,omitempty"`
	Hint              string             `json:"hint,omitempty"`
	Executor          string             `json:"executor,omitempty"`
	RecommendedEngine string             `json:"recommended_engine,omitempty"`
	Reason            string             `json:"reason,omitempty"`
	OmegaComparison   map[string]float64 `json:"omega_comparison,omitempty"`
	SessionID         string             `json:"session_id,omitempty"`
}

type RedispatchOutcome struct {
	ResolutionError   string                `json:"resolution_error,omitempty"`
	SubmissionError   string                `json:"submission_error,omitempty"`
	SubmissionOutcome SubmissionDisposition `json:"submission_outcome,omitempty"`
	// AdmissionKey is the producer key, including one generated when omitted.
	AdmissionKey    string    `json:"admission_key"`
	RunID           string    `json:"run_id"`
	DispatchedAt    time.Time `json:"dispatched_at"`
	TaskID          string    `json:"task_id"`
	Status          string    `json:"status"`
	Queue           string    `json:"queue"`
	Workflow        string    `json:"workflow,omitempty"`
	WorkflowState   string    `json:"workflow_state,omitempty"`
	Executor        string    `json:"executor,omitempty"`
	Model           string    `json:"model,omitempty"`
	PreviousModel   string    `json:"previous_model,omitempty"`
	GateName        string    `json:"gate_name,omitempty"`
	PreviousAttempt int       `json:"previous_attempt,omitempty"`
	EscalationID    string    `json:"escalation_id,omitempty"`
	Hint            string    `json:"hint,omitempty"`
	// SessionID is the persistent work-session id opened by the daemon
	// before redispatch SubmitTask. Each intentional redispatch opens a fresh
	// audit session. A replay reports the frozen session but cannot submit.
	// Empty when no WorkSessionBeginner is wired.
	SessionID string `json:"session_id,omitempty"`
}
