package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestDaemonBridgeDesignPreconditions(t *testing.T) {
	for _, bridge := range []string{"scheduler", "worker", "lifecycle_service"} {
		t.Run(bridge, func(t *testing.T) {
			for _, approval := range []string{"missing", model.DesignApprovalAttestation, model.DesignApprovalOperatorOverride} {
				t.Run(approval, func(t *testing.T) {
					testDaemonDesignEntry(t, bridge, approval)
				})
			}
		})
	}
}

func testDaemonDesignEntry(t *testing.T, bridge, approval string) {
	t.Helper()
	const actor = "design-author"
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	ctx := t.Context()
	store, root := newEscalateCrashStore(t)
	writeBridgeDesignProcess(t, root)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	base := service.NewTaskService(service.DepsFromFullStore(store))
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "daemon design policy"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := base.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "requires a design", NeedsDesign: true})
	if err != nil {
		t.Fatal(err)
	}
	receiptID := seedBridgeDesignApproval(t, store, base, task.ID, actor, approval)
	enter := daemonDesignEntry(t, bridge, p, store, root, task.ID, actor, base)

	// An execution-only edge isolates the registry from the storage writer's
	// separate approval check on projected work entry.
	err = enter("approval_probe")
	row, readErr := store.GetTask(ctx, task.ID)
	if readErr != nil || row.Status != model.TaskStatusClaimed || row.ClaimedBy != actor {
		t.Fatalf("execution-only edge disturbed the stored claim: %+v (%v)", row, readErr)
	}
	if approval == "missing" {
		if err == nil || !strings.Contains(err.Error(), "no approved design review or valid operator override") {
			t.Fatalf("expected design approval refusal, got %v", err)
		}
		t.Log("refused missing design approval with the claim intact")
		return
	}
	if err != nil {
		t.Fatalf("execution edge refused valid %s: %v", approval, err)
	}
	if err := enter("in_progress"); err != nil {
		t.Fatalf("work entry refused valid %s: %v", approval, err)
	}
	rows, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID, Descending: true, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ToStatus != "in_progress" || rows[0].ActionAudit == nil || rows[0].ActionAudit.DesignApproval == nil {
		t.Fatal("work entry lacks design approval audit")
	}
	evidence := rows[0].ActionAudit.DesignApproval
	if evidence.Source != approval || evidence.ReceiptID != receiptID {
		t.Fatalf("work entry approval = %q, receipt match = %v, want %q with its original receipt", evidence.Source, evidence.ReceiptID == receiptID, approval)
	}
	t.Logf("admitted work and recorded approval_source=%s with the original receipt", evidence.Source)
}

func writeBridgeDesignProcess(t *testing.T, root string) {
	t.Helper()
	const data = `process: {name: software-engineering}
initial: todo
states:
  - {name: todo, claimable: true, claim_target: claimed}
  - {name: needs_design, claimable: true, claim_target: claimed, executor_action: design}
  - {name: design_ready}
  - {name: ready_for_implementation, claimable: true, claim_target: claimed}
  - {name: claimed}
  - {name: approval_probe}
  - {name: in_progress, executor_action: implement}
  - {name: completed, terminal: true, terminal_kind: success}
transitions:
  - {from: todo, to: [claimed, needs_design]}
  - {from: needs_design, to: [claimed, design_ready]}
  - {from: design_ready, to: [ready_for_implementation]}
  - {from: ready_for_implementation, to: [claimed]}
  - {from: claimed, to: [in_progress, approval_probe]}
  - {from: approval_probe, to: [in_progress]}
  - {from: in_progress, to: [completed]}
preconditions:
  - transition: {from: claimed, to: approval_probe}
    check: approved_design_if_required
  - transition: {from: claimed, to: in_progress}
    check: approved_design_if_required
`
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedBridgeDesignApproval(t *testing.T, store *sqlite.SQLiteStore, tasks *service.TaskService, taskID, author, approval string) string {
	t.Helper()
	if approval == "missing" {
		return ""
	}
	ctx := t.Context()
	const content = `<problem_analysis>context</problem_analysis><proposed_solution>solution<alternatives_considered>other</alternatives_considered></proposed_solution><implementation_plan>implement<phases>test</phases></implementation_plan><technical_decisions>reuse</technical_decisions><testing_strategy>verify</testing_strategy><risk_assessment>compatibility</risk_assessment>`
	designs := service.NewDesignService(store, service.WithTaskLifecyclePort(tasks), service.WithReviewResultStore(store))
	design, err := designs.Create(ctx, model.CreateDesign{TaskID: taskID, Content: content, Author: author})
	if err != nil {
		t.Fatal(err)
	}
	attestations := service.NewDesignAttestationService(store, tasks)
	if approval == model.DesignApprovalOperatorOverride {
		result, err := attestations.ApproveByOperator(ctx, design.ID, "fixture operator", "review provider unavailable")
		if err != nil {
			t.Fatal(err)
		}
		return result.Approval.OperatorOverride.ID
	}
	task, err := tasks.Get(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	structural, err := designgate.NewDesignReviewPipeline("local", service.NewKnowledgeService(store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(design.Content), TaskID: taskID, ProjectID: task.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, structural)
	if err != nil {
		t.Fatal(err)
	}
	result, err := attestations.Attest(ctx, service.DesignAttestationCommand{
		TaskID: taskID, StructuralReviewID: receipt.ID, ReviewerID: "independent-reviewer", ReviewerKind: "agent", Verdict: "APPROVED",
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Attestation.ID
}

func daemonDesignEntry(t *testing.T, bridge string, p *weftlocal.Plugin, store *sqlite.SQLiteStore, root, taskID, actor string, base *service.TaskService) func(string) error {
	t.Helper()
	ctx := t.Context()
	from := "claimed"
	switch bridge {
	case "scheduler":
		b, err := newDaemonSchedulerBackend(p)
		if err != nil {
			t.Fatal(err)
		}
		a, _, err := store.GrantSchedulerAcquisition(ctx, taskID, root, actor, time.Minute, time.Now, func(tx storage.Store) error {
			_, err := base.InTransaction(tx).Claim(ctx, taskID, actor)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return func(state string) error {
			cmd := daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}
			digest, err := daemonproto.SchedulerLifecycleCommandDigest(a, cmd)
			if err != nil {
				t.Fatal(err)
			}
			_, err = b.handleLifecycleApply(ctx, daemonDesignParams(t, daemonproto.SchedulerLifecycleApplyParams{
				Version: 1, Acquisition: a, Command: cmd, CommandDigest: digest, EffectID: uuid.NewString(),
			}))
			return err
		}
	case "worker":
		return workerDesignEntry(t, p, taskID, actor)
	case "lifecycle_service":
		// The task-ID workflow RPC is retired. Exercise the service actually
		// constructed by this backend without reopening the retired route.
		b, err := newDaemonLifecycleBackend(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := base.Claim(ctx, taskID, actor); err != nil {
			t.Fatal(err)
		}
		return func(state string) error {
			return b.taskSvc.EnterWorkflowState(ctx, taskID, actor, from, state)
		}
	default:
		t.Fatalf("unknown bridge %q", bridge)
		return nil
	}
}

func workerDesignEntry(t *testing.T, p *weftlocal.Plugin, taskID, actor string) func(string) error {
	t.Helper()
	ctx := t.Context()
	b, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	b.captureProcessHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) { return host, nil }
	root := p.DaemonCapabilities().ProjectRoot()
	if _, err := b.handleRegister(ctx, daemonDesignParams(t, bindingRegisterParams(actor, root))); err != nil {
		t.Fatal(err)
	}
	payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"prompt":"design fixture"}`), RequiredEngine: "engine"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: taskID, RawPayload: payload, ProjectRoot: root}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.handleLease(ctx, daemonDesignParams(t, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: host, RunContractVersion: daemonproto.RunContractVersion}))
	if err != nil {
		t.Fatal(err)
	}
	var lease daemonproto.WorkerLeaseResult
	if err := json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	binding := characterizationBinding(lease)
	if _, err := b.handleAck(ctx, daemonDesignParams(t, hostproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken})); err != nil {
		t.Fatal(err)
	}
	return func(state string) error {
		_, err := b.handleWorkflowState(ctx, daemonDesignParams(t, hostproto.BoundWorkerWorkflowStateParams{
			WorkerExecutionBinding:    binding,
			WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: lease.LeaseToken, From: "claimed", State: state},
		}))
		return err
	}
}

func daemonDesignParams(t *testing.T, request any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
