package receiptprovider

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/daemonproto/settlementtest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestSettlementConformance(t *testing.T) {
	settlementtest.Run(t, func(t *testing.T) settlementtest.Fixture {
		path := filepath.Join(t.TempDir(), "documents.json")
		pending := func(id, task string) daemonproto.DispatchPendingEscalation {
			return daemonproto.DispatchPendingEscalation{ID: id, TaskID: task, Revision: "pending-r1", Question: "question", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{}}
		}
		p, err := OpenSettlement(path, pending("decision", "task"), pending("other", "other-task"))
		if err != nil {
			t.Fatal(err)
		}
		base := conformancetest.Fixture{TaskID: "task", EscalationID: "decision", RepoRoot: "/project", Actor: "actor"}
		base.Invoke = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			return p.Invoke(ctx, method, raw)
		}
		base.BuildAcceptanceRequest = func(_ context.Context, b daemonproto.DispatchLifecycleBinding) (json.RawMessage, error) {
			return json.Marshal(map[string]any{"admission_key": b.ProviderAdmissionKey, "task_id": b.TaskID, "run_admission": executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)}, "task_spec": []byte(`{}`), "required_engine": "engine", "labels": map[string]string{"project_root": b.RepoRoot}, "contract": map[string]string{"execution_timeout": "30m"}})
		}
		base.Accept = func(ctx context.Context, a conformancetest.Acceptance) (daemonproto.DispatchLifecycleReceipt, error) {
			result, err := p.SubmitGuarded(ctx, hostproto.EnqueueParams{RunContractVersion: 1, LifecycleBinding: &a.Binding, LifecycleHandle: &a.Handle, SessionOwnershipToken: a.OwnershipToken, AcceptanceEffectID: a.EffectID, RequestDigest: a.RequestDigest, ExpectedDedupNamespaceID: a.ExpectedProviderNamespace, Request: a.Request, AvailableExecutors: []string{"engine"}})
			if err != nil {
				return daemonproto.DispatchLifecycleReceipt{}, err
			}
			return *result.LifecycleReceipt, nil
		}
		return settlementtest.Fixture{Fixture: base, Restart: func(context.Context) error { var err error; p, err = OpenSettlement(path); return err }, Rotate: func(context.Context) error { return p.RotateSnapshot() }, ManualAnswer: func(ctx context.Context) error { return p.AnswerPending(ctx, "decision") }, AddNext: func(context.Context) error { return p.AddPending(pending("next", "task")) }, Terminalize: func(context.Context) error { p.TerminalizeTransferred("task"); return p.RotateSnapshot() }}
	})
}
