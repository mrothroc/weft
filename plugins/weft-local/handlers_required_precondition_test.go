package weftlocal

import (
	"errors"
	"path/filepath"
	"testing"

	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

// Required-field validation must not REPLACE a handler's precondition: a
// request that supplies every required field must still fail exactly as it did
// before the validator existed. These tests pin the two preconditions that run
// inside a handler body, and pin their ORDER relative to validation.
//
// The escalation half reuses the case in escalation_store_test.go
// (TestEscalationStoreOwnership/rootless-nil), and the scope half reuses
// workspace_reads_test.go (TestWorkspaceScopedReads, cases
// "unbound-refusal"/"zero-project-refusal"/"missing-workspace-refusal"); this
// file adds the explicit ordering assertions those tests do not state.
func TestRequiredFieldsDoNotDisplacePreconditions(t *testing.T) {
	t.Run("escalation-store-precondition-still-fires", func(t *testing.T) {
		p, err := New(filepath.Join(t.TempDir(), "sdlc.db"), WithProjectRoot("  "), WithEscalationStore(nil))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.Close() }()
		if p.escStore != nil {
			t.Fatal("rootless capability configured")
		}

		// Valid required fields, no capability: today's precondition, unchanged.
		_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{
			"action": "resolve_escalation", "escalation_id": "esc-1", "answer": "yes",
		}))
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "FAILED_PRECONDITION" {
			t.Fatalf("valid fields: error=%v, want FAILED_PRECONDITION", err)
		}
		const want = "escalation store unavailable: no project root or escalation store configured"
		if pe.Message != want {
			t.Fatalf("precondition message=%q, want %q", pe.Message, want)
		}

		// Ordering: a blank required field is refused by the validator BEFORE
		// the capability precondition, so the caller is told about the field it
		// controls rather than about a missing store.
		_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{
			"action": "resolve_escalation", "answer": "yes",
		}))
		assertInvalidParamsNames(t, err, "escalation_id")
	})

	t.Run("workspace-scope-precondition-still-fires", func(t *testing.T) {
		t.Setenv("WEFT_WORKSPACE", "")
		for _, surface := range []struct{ entity, action string }{
			{"decisions", "search"},
			{"knowledge", "search"},
		} {
			t.Run(surface.entity+"."+surface.action, func(t *testing.T) {
				p := testPlugin(t)

				// A valid query, no project scope: today's refusal, unchanged.
				_, err := p.HandleRequest(t.Context(), surface.entity, mustMarshal(t, map[string]any{
					"action": surface.action, "query": "scope-probe",
				}))
				var pe *ProtocolError
				if !errors.As(err, &pe) || pe.Code != scope.RequiredCode {
					t.Fatalf("valid query: error=%v, want %s", err, scope.RequiredCode)
				}
				if pe.Message != scope.RequiredMessage {
					t.Fatalf("scope message=%q, want %q", pe.Message, scope.RequiredMessage)
				}

				// Ordering: the validator owns the blank query, so the refusal
				// names the field instead of the scope.
				_, err = p.HandleRequest(t.Context(), surface.entity, mustMarshal(t, map[string]any{
					"action": surface.action,
				}))
				assertInvalidParamsNames(t, err, "query")
			})
		}
	})
}
