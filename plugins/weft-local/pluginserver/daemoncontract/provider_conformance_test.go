package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestPublicProviderConformance(t *testing.T) {
	conformancetest.Run(t, func(t *testing.T, scenario conformancetest.Scenario) conformancetest.Fixture {
		h := newDispatchMCPTestHarness(t)
		status := model.TaskStatusReadyForImplementation
		escalation := ""
		if scenario == conformancetest.ScenarioRedispatch {
			status = model.TaskStatusEscalated
			escalation = "escalation"
		}
		task := h.seedTask(t, "conformance", status)
		invoke := func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			reply := h.Call(method, raw)
			if reply.Error != nil {
				return nil, reply.Error
			}
			return reply.Result, nil
		}
		return conformancetest.Fixture{Actor: hostproto.RedispatchClaimant, TaskID: task, EscalationID: escalation, RepoRoot: h.root, Invoke: invoke,
			BuildAcceptanceRequest: func(_ context.Context, b daemonproto.DispatchLifecycleBinding) (json.RawMessage, error) {
				spec, err := json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]any{"work_session_id": b.SessionID}}})
				if err != nil {
					return nil, err
				}
				return json.Marshal(dispatch.EnqueueRequest{TaskID: b.TaskID, AdmissionKey: b.ProviderAdmissionKey, Run: executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)}, TaskSpec: spec, RequiredEngine: "fixture", Labels: map[string]string{"project_root": b.RepoRoot}, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}})
			},
			Accept: func(ctx context.Context, a conformancetest.Acceptance) (daemonproto.DispatchLifecycleReceipt, error) {
				request := hostproto.EnqueueParams{RunContractVersion: 1, Request: a.Request, AvailableExecutors: []string{"fixture"}, ExpectedDedupNamespaceID: a.ExpectedProviderNamespace, LifecycleBinding: &a.Binding, LifecycleHandle: &a.Handle, AcceptanceEffectID: a.EffectID, RequestDigest: a.RequestDigest, SessionOwnershipToken: a.OwnershipToken}
				var zero daemonproto.DispatchLifecycleReceipt
				raw, err := json.Marshal(request)
				if err != nil {
					return zero, err
				}
				reply, err := invoke(ctx, hostproto.MethodEnqueue, raw)
				if err != nil {
					return zero, err
				}
				checked, err := hostproto.DecodeGuardedEnqueueResult(reply, request)
				if err != nil {
					return zero, err
				}
				return *checked.LifecycleReceipt, nil
			},
			AcceptedCount: func(ctx context.Context) (int, error) {
				rows, err := h.store.ListQueueRows(ctx, storage.QueueReadFilter{TaskID: task, Limit: 100})
				return len(rows), err
			},
		}
	})
}
func TestPublicArtifactConformance(t *testing.T) {
	h := startDaemonStdioSession(t, func(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
		return pluginserver.RegisterTaskAdhocHandlers(r, p), nil
	})
	conformancetest.RunArtifactHooks(t, func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		reply := h.Call(method, raw)
		if reply.Error != nil {
			return nil, reply.Error
		}
		return reply.Result, nil
	})
}
