package daemoncontract_test

import (
	"testing"
)

// These tests pin the scheduler_evaluate_transition wire shapes to the HOST
// client structs in internal/cli/daemon_transition_plugin_backend.go. The host
// package is not importable from the plugin tree, so the host structs are
// re-declared verbatim in bridge_daemon_dispatch_test.go
// (hostEvaluateTransitionParams, hostEvaluateTransitionResult,
// hostTransitionSubject, hostViolation). If the plugin handler's JSON contract
// drifts from the host client, these tests fail. DO NOT edit a struct to make a
// test pass; if it must change, the host client changed too and both must move
// together.

func TestDispatchContract_ParamShape(t *testing.T) {
	t.Parallel()
	p := hostEvaluateTransitionParams{
		ProcessName: "sdlc",
		From:        "in_progress",
		To:          "completed",
		Checks:      []string{"approved_design_if_required"},
		Subject:     hostTransitionSubject{Kind: "weftlocal.sdlc-task", ID: "t1", Status: "in_progress"},
	}
	assertKeys(t, jsonKeys(t, p), []string{
		"process_name", "from", "to", "checks", "subject",
	})
	assertKeys(t, jsonKeys(t, p.Subject), []string{
		"kind", "id", "status",
	})
}

func TestDispatchContract_SubjectKindOmitempty(t *testing.T) {
	t.Parallel()
	// kind is omitempty: the host typically sends only id/status (the plugin
	// reloads canonical data), so an empty kind must drop out.
	s := hostTransitionSubject{ID: "t1", Status: "in_progress"}
	assertKeys(t, jsonKeys(t, s), []string{"id", "status"})
}

func TestDispatchContract_ResultShape(t *testing.T) {
	t.Parallel()
	r := hostEvaluateTransitionResult{
		Allow:                false,
		Reason:               "no approved design review",
		Violations:           []hostViolation{{Type: "precondition_failed", Description: "x", Severity: "high"}},
		Checked:              []string{"approved_design_if_required"},
		EdgeChecked:          false,
		PreconditionsChecked: true,
		GatesChecked:         false,
	}
	assertKeys(t, jsonKeys(t, r), []string{
		"allow", "reason", "violations", "checked",
		"edge_checked", "preconditions_checked", "gates_checked",
	})
	assertKeys(t, jsonKeys(t, r.Violations[0]), []string{
		"type", "description", "severity",
	})
}
