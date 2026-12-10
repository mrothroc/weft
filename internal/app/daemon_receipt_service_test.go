package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestReceiptServiceCancelledUnexposedSubmissionCompensates(t *testing.T) {
	root := characterizationAppIsolation(t)
	provider, store := journalAppProvider(t, root)
	tr := &journalAppTransport{provider: provider, store: store}
	_, bindings := journalAppBindings(t, root, tr)
	d := bindings.Deps
	service := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, Registry: journalFixtureRegistry(t), AdmissionScope: d.AdmissionScope, ValidateBindings: d.ValidateBindings, Enqueuer: d.Enqueuer, LocalEnqueuer: d.LocalEnqueuer, Hydration: d.DispatchDeps, PrerequisitePolicy: d.PrerequisitePolicy, WorkSessionBeginner: d.WorkSessionBeginner})
	ctx, cancel := context.WithCancel(t.Context())
	prepared, err := service.PrepareEnqueue(ctx, dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "cancelled"}, dispatch.ConfigSnapshot{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	result, err := prepared.Submit(ctx)
	if !errors.Is(err, context.Canceled) || result.SubmissionOutcome != dispatch.SubmissionRejected {
		t.Fatalf("unexposed cancelled submission was not compensated: disposition=%s %v", result.SubmissionOutcome, err)
	}
	prepared.FinalizeSession(ctx)
	var state, status string
	if err = store.DB().QueryRow("SELECT r.state,s.status FROM dispatch_session_reservations r JOIN work_sessions s ON s.id=r.session_id").Scan(&state, &status); err != nil || state != "abandoned" || status != "abandoned" {
		t.Fatalf("reservation=%s session=%s err=%v", state, status, err)
	}
	if tr.calls != 0 {
		t.Fatal("cancelled unexposed submission reached enqueue")
	}
}

type receiptWorkspace struct{}

func (receiptWorkspace) Upload(context.Context, string, string) (*coreproto.WorkspaceUploadResult, error) {
	return &coreproto.WorkspaceUploadResult{ArtifactURI: "fixture://archive", SHA256: strings.Repeat("a", 64)}, nil
}
func TestReceiptServiceUploadedSubmissionKeepsBoundRoutingRoot(t *testing.T) {
	root := characterizationAppIsolation(t)
	provider, store := journalAppProvider(t, root)
	calls := 0
	var request mcp.EnqueueRequest
	q := mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodEnqueue {
			calls++
			p, err := daemonproto.DecodeGuardedEnqueueParams(raw)
			if err != nil {
				return nil, err
			}
			if err = json.Unmarshal(p.Request, &request); err != nil {
				return nil, err
			}
		}
		return invokePushFixture(ctx, provider, method, raw)
	}, func() []string { return []string{"engine"} })
	service := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, Enqueuer: q, WorkspaceUploader: receiptWorkspace{}})
	prepared, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", Target: "cloud"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatalf("uploaded request lost bound routing root: %v", err)
	}
	if calls != 1 || request.Labels["project_root"] != root || request.Contract.WorkspaceMode != "tarball" {
		t.Fatal("guarded routing identity changed")
	}
	var rows int
	if err = store.DB().QueryRow("SELECT count(*) FROM task_queue").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows=%d %v", rows, err)
	}
}

func TestReceiptServiceReconcilesLostReopenAcknowledgement(t *testing.T) {
	root := characterizationAppIsolation(t)
	characterizationSeedEscalation(t, root, "task")
	provider, store := journalAppProvider(t, root)
	if _, err := store.DB().Exec("UPDATE tasks SET status='escalated' WHERE id='task'"); err != nil {
		t.Fatal(err)
	}
	tr := &journalAppTransport{provider: provider, store: store, fault: "lost_reopen_ack"}
	tool, _ := journalAppBindings(t, root, tr)
	first, err := journalAppCall(t, tool, true)
	if err == nil || tr.reopens != 1 || tr.calls != 0 {
		t.Fatalf("lost reopen ack not retained: reopens=%d enqueues=%d err=%v", tr.reopens, tr.calls, err)
	}
	restarted, _ := journalAppBindings(t, root, tr)
	again, err := journalAppCall(t, restarted, true)
	if err != nil || tr.reopens != 1 || tr.calls != 1 || again["run_id"] != first["run_id"] || again["session_id"] != first["session_id"] {
		t.Fatalf("reopen receipt not reconciled: reopens=%d enqueues=%d err=%v", tr.reopens, tr.calls, err)
	}
	journalAssertAcceptedEvidence(t, root, first["run_id"])
	var receipts int
	if err = store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='reopen'").Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("reopen receipt count=%d %v", receipts, err)
	}
}
