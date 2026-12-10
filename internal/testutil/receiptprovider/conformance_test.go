package receiptprovider

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestPublicProviderConformance(t *testing.T) {
	conformancetest.Run(t, func(t *testing.T, scenario conformancetest.Scenario) conformancetest.Fixture {
		count := 0
		p := New(Hooks{Submit: func(context.Context, hostproto.EnqueueParams) error { count++; return nil }})
		escalation := ""
		if scenario == conformancetest.ScenarioRedispatch {
			escalation = "escalation"
		}
		return conformancetest.Fixture{Actor: hostproto.RedispatchClaimant, TaskID: "subject", EscalationID: escalation, RepoRoot: t.TempDir(), Invoke: p.Invoke,
			BuildAcceptanceRequest: func(_ context.Context, b daemonproto.DispatchLifecycleBinding) (json.RawMessage, error) {
				return json.Marshal(map[string]any{"task_id": b.TaskID, "admission_key": b.ProviderAdmissionKey, "run_admission": executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)}, "task_spec": []byte(`{}`), "required_engine": "fixture", "labels": map[string]string{"project_root": b.RepoRoot}, "contract": map[string]string{"execution_timeout": "30m"}})
			},
			Accept: func(ctx context.Context, a conformancetest.Acceptance) (daemonproto.DispatchLifecycleReceipt, error) {
				request := hostproto.EnqueueParams{RunContractVersion: 1, Request: a.Request, AvailableExecutors: []string{"fixture"}, ExpectedDedupNamespaceID: a.ExpectedProviderNamespace, LifecycleBinding: &a.Binding, LifecycleHandle: &a.Handle, AcceptanceEffectID: a.EffectID, RequestDigest: a.RequestDigest, SessionOwnershipToken: a.OwnershipToken}
				var zero daemonproto.DispatchLifecycleReceipt
				result, err := p.SubmitGuarded(ctx, request)
				if err != nil {
					return zero, err
				}
				raw, err := json.Marshal(result)
				if err != nil {
					return zero, err
				}
				checked, err := hostproto.DecodeGuardedEnqueueResult(raw, request)
				if err != nil {
					return zero, err
				}
				return *checked.LifecycleReceipt, nil
			},
			AcceptedCount: func(context.Context) (int, error) { return count, nil },
		}
	})
}
