package daemonproto

import coreresult "wefthq.dev/weft/core/result"

// Gated-dispatch (precondition) protocol method name. Served by the plugin's
// bridge_daemon_dispatch.go handler; driven by the host's
// pluginTransitionBackend (process.PreconditionRouter).
const (
	MethodSchedulerEvaluateTransition = "scheduler_evaluate_transition"
)

// TransitionSubject is the neutral transition subject the host sends. Only
// kind/id/status cross the wire — the plugin reloads the canonical row from
// its own store and must not trust host-supplied domain fields.
type TransitionSubject struct {
	Kind   string `json:"kind,omitempty"`
	ID     string `json:"id"`
	Status string `json:"status"`
}

// EvaluateTransitionParams is the scheduler_evaluate_transition request.
type EvaluateTransitionParams struct {
	ProcessName string            `json:"process_name"`
	From        string            `json:"from"`
	To          string            `json:"to"`
	Checks      []string          `json:"checks"`
	Subject     TransitionSubject `json:"subject"`
}

// EvaluateTransitionResult is the scheduler_evaluate_transition response. A
// business denial is Allow=false (never a protocol error). Violation entries
// are the canonical neutral type core/result.Violation
// (type, description, severity and optional remedy) — producer and consumer decode the same
// declaration, so they cannot drift.
type EvaluateTransitionResult struct {
	Allow                bool                   `json:"allow"`
	Reason               string                 `json:"reason"`
	Violations           []coreresult.Violation `json:"violations"`
	Checked              []string               `json:"checked"`
	EdgeChecked          bool                   `json:"edge_checked"`
	PreconditionsChecked bool                   `json:"preconditions_checked"`
	GatesChecked         bool                   `json:"gates_checked"`
}
