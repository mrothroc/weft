package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestWorkflowGateErrorRecorded(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			b := &auditRecoveryBackend{claim: "owner"}
			w, lease, p, cp, _ := auditLoop(t, auto, b, b, "error", malformedAuditError())
			err := w.runTask(context.Background(), lease)
			if !isHandledOutcome(err) {
				t.Fatalf("error=%v", err)
			}
			if len(b.records) != 1 {
				t.Fatalf("gate error rows=%d, want 1", len(b.records))
			}
			r := b.records[0]
			raw, _ := json.Marshal(r)
			var fields map[string]any
			_ = json.Unmarshal(raw, &fields)
			if r.Outcome != "error" || r.Passed || r.Diagnostic != malformedAuditError().Error() || fields["error_class"] != "malformed_evidence" || r.Engine != "engine" || r.Model != "model" || r.Attempt != 1 || r.EvaluationID == "" || r.SchemaVersion != 1 || r.TaskID != lease.TaskID || r.GateName != "remote_check" || r.PolicyAction != "none" || len(r.Violations) != 0 || r.UnavailabilityClass != "" || r.UnavailableReason != "" {
				t.Fatalf("record=%s", raw)
			}
			from, to := "working", "checked"
			if auto {
				from, to = "inspect", "done"
			}
			if r.FromState != from || r.ToState != to {
				t.Fatalf("edge=%s->%s", r.FromState, r.ToState)
			}
			if !reflect.DeepEqual(b.order, []string{"record", "fail"}) || len(b.escalateCalls) != 0 || p.cleanedUp != 1 || cp.deleteCount != 1 {
				t.Fatalf("order=%v escalate=%d cleanup=%d deletes=%d", b.order, len(b.escalateCalls), p.cleanedUp, cp.deleteCount)
			}
		})
	}
}

// An error row is not a rejected verdict and must never invoke omega policy.
type forbiddenAuditOmega struct{ t *testing.T }

func (q forbiddenAuditOmega) GetEngineOmegaAtGate(context.Context, string, string) (float64, bool) {
	q.t.Error("error row entered omega policy")
	return 1, true
}
func TestWorkflowGateErrorExcludesOmega(t *testing.T) {
	b := &auditRecoveryBackend{claim: "owner"}
	w, lease, _, _, _ := auditLoop(t, false, b, b, "error", malformedAuditError())
	w.SetOmegaQuerier(forbiddenAuditOmega{t})
	_ = w.runTask(context.Background(), lease)
	if len(b.records) != 1 || b.records[0].Outcome != "error" || len(b.escalateCalls) != 0 {
		t.Fatalf("records=%v escalations=%v", b.records, b.escalateCalls)
	}
}

var _ executor.GateEvaluationRecorder = (*auditRecoveryBackend)(nil)
