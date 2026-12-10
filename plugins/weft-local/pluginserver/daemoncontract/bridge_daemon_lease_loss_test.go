package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	hostexecutor "wefthq.dev/weft/internal/executor"
	hostmcp "wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestWorkerOwnershipRefusalReachesHostAsLeaseLost(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"owned"}`), executor.TaskContract{}, "claude", nil)
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{ExecutionID: lease.ExecutionID, TaskID: taskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
	if _, err := h.TaskSvc.Claim(context.Background(), taskID, "foreign-owner"); err != nil {
		t.Fatal(err)
	}
	response := h.Call("worker_gate_evaluation", daemonproto.WorkerGateEvaluationParams{WorkerExecutionBinding: public.BindingFromContext(executor.WithLeaseBinding(context.Background(), binding)), Record: executor.GateEvaluationRecord{TaskID: taskID, GateName: "inspect"}})
	if response.Error == nil || response.Error.Code != public.CodeLeaseLost {
		t.Fatalf("real owner refusal crossed bridge as %v; want LEASE_LOST", response.Error)
	}
	err := cli.MapPluginWorkerError(executor.WithLeaseBinding(context.Background(), binding), response.Error)
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.ObservedAt.IsZero() || lost.Loss.Reason != executor.LeaseLossOwnerMismatch || lost.Loss.TaskID != taskID || lost.Loss.ExecutionID != binding.ExecutionID || lost.Loss.Lease != binding.Lease {
		t.Fatalf("host lost structured owner_mismatch: %v", err)
	}
}

func TestWorkerLossClosesExactSessionAndDaemonStatus(t *testing.T) {
	t.Parallel()
	for _, reason := range []executor.LeaseLossReason{executor.LeaseLossOwnerMismatch, executor.LeaseLossCancelled} {
		t.Run(string(reason), func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			registerSessionRootWorker(t, h)
			taskID := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
			session, err := h.Store.BeginWorkSession(context.Background(), model.BeginWorkSession{AgentID: "dispatcher", TaskID: taskID, RepoRoot: h.Root, ExecutionSource: "daemon", BaselineGitSHA: "baseline", Metadata: map[string]string{"lineage": "keep"}})
			if err != nil {
				t.Fatal(err)
			}
			spec := json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, session.ID))
			payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: spec, RequiredEngine: "claude"})
			if _, err := h.Store.DB().Exec("UPDATE task_queue SET task_spec=? WHERE task_id=?", []byte(payload), taskID); err != nil {
				t.Fatal(err)
			}
			var lease public.WorkerLeaseResult
			if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
				t.Fatal(err)
			}
			if lease.ExecutionID == "" {
				t.Fatal("acquisition did not issue ExecutionID")
			}
			reporter := service.NewSDLCProvenanceReporter(h.Store, service.NewSDLCPrerequisitePolicy(), h.Store)
			tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: h.Root, ProvenanceReporter: reporter}, nil)
			if count := activeSessionCount(t, tool); count != 1 {
				t.Fatalf("worker registry active_work_sessions positive control=%d; want 1", count)
			}
			loss := executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: taskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Reason: reason}
			servertest.MustResultBytes(t, h.Call(public.MethodWorkerLeaseLost, public.WorkerLeaseLostParams{Loss: loss}))
			servertest.MustResultBytes(t, h.Call(public.MethodWorkerLeaseLost, public.WorkerLeaseLostParams{Loss: loss}))
			closed, err := h.Store.GetWorkSession(context.Background(), session.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := model.WorkSessionStatusRevoked
			if reason == executor.LeaseLossCancelled {
				want = model.WorkSessionStatusCancelled
			}
			if closed.Status != want || closed.EndedAt == nil || closed.BaselineGitSHA != "baseline" || closed.Metadata["lineage"] != "keep" {
				t.Fatalf("wrong exact session closure: %+v", closed)
			}
			observed, parseErr := timefmt.Parse(closed.Metadata["lease_loss_observed_at"])
			if parseErr != nil || observed.IsZero() || time.Since(observed) > time.Minute {
				t.Fatalf("loss closure recorded unusable observation time: %q (%v)", closed.Metadata["lease_loss_observed_at"], parseErr)
			}
			if reason == executor.LeaseLossCancelled && closed.Metadata["terminal_reason"] != "cancelled" {
				t.Fatal("cancelled session missing shared terminal_reason vocabulary")
			}
			if count := activeSessionCount(t, tool); count != 0 {
				t.Fatalf("revoked session remains in worker registry active_work_sessions: %d", count)
			}
		})
	}
}
func activeSessionCount(t *testing.T, tool *hostmcp.WorkerTool) int {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "worker"
	req.Params.Arguments = map[string]any{"action": "list", "view": "registry"}
	result, err := tool.Handle(context.Background(), req)
	if err != nil || result.IsError {
		t.Fatalf("worker registry view failed: %v %+v", err, result)
	}
	var status struct {
		Active []json.RawMessage `json:"active_work_sessions"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &status); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, raw := range status.Active {
		var row struct {
			ID string `json:"active_session_id"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		if row.ID != "" {
			count++
		}
	}
	return count
}

func TestWorkerSessionBindingProtectsSuccessor(t *testing.T) {
	// Non-managed re-grant: an expired tmpdir grant is held under its recorded
	// allocation instead, so the non-managed arm is project_root.
	for _, kind := range []string{public.ExternalEffectWorkspaceManaged, public.ExternalEffectWorkspaceProject} {
		t.Run(kind, func(t *testing.T) { testWorkerSessionBindingProtectsSuccessor(t, kind) })
	}
}

func testWorkerSessionBindingProtectsSuccessor(t *testing.T, kind string) {
	// AC 9 legacy control: this original regrant case uses a pre-capability
	// grant policy (stored by the provider), not an unknown declared hold.

	h := servertest.NewWorkerHarness(t)
	restoreManifest := legacyProviderManifest(t)
	registerSessionRootWorker(t, h, kind)
	restoreManifest()
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	session, err := h.Store.BeginWorkSession(context.Background(), model.BeginWorkSession{AgentID: "dispatcher", TaskID: id, RepoRoot: h.Root, ExecutionSource: "daemon", BaselineGitSHA: "baseline", Metadata: map[string]string{"lineage": "preserved"}})
	if err != nil {
		t.Fatal(err)
	}
	payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, session.ID)), RequiredEngine: "engine"})
	if _, err = h.Store.DB().Exec(`UPDATE task_queue SET task_spec=? WHERE task_id=?`, []byte(payload), id); err != nil {
		t.Fatal(err)
	}
	var first, second public.WorkerLeaseResult
	if err = json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &first); err != nil {
		t.Fatal(err)
	}
	if _, err = h.Store.DB().Exec(`UPDATE task_queue SET lease_expires_at=datetime('now','-1 minute') WHERE task_id=?`, id); err != nil {
		t.Fatal(err)
	}
	replacement := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if kind == public.ExternalEffectWorkspaceManaged {
		if replacement.Error == nil || replacement.Error.Code != daemonproto.CodeNoTasks {
			t.Fatal("managed expiry admitted a replacement session")
		}
		assertManagedWithoutLocatorHeld(t, h.Store.DB(), first.LeaseToken)
		return
	}
	if err = json.Unmarshal(servertest.MustResultBytes(t, replacement), &second); err != nil {
		t.Fatal(err)
	}
	if first.ExecutionID == second.ExecutionID || second.ExecutionID == "" {
		t.Fatal("acquisitions reused execution identity")
	}
	var spec struct {
		Context struct {
			Extra map[string]string `json:"extra"`
		} `json:"context"`
	}
	if err = json.Unmarshal(second.TaskSpec, &spec); err != nil {
		t.Fatal(err)
	}
	successorID := spec.Context.Extra["work_session_id"]
	if successorID == "" || successorID == session.ID {
		t.Fatal("successor reused predecessor session")
	}
	old, err := h.Store.GetWorkSession(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != model.WorkSessionStatusRevoked {
		t.Fatal("old session remained active")
	}
	loss := executor.LeaseLoss{ExecutionID: first.ExecutionID, TaskID: id, Lease: executor.LeaseRef{Token: first.LeaseToken, Generation: first.LeaseGeneration}, Reason: executor.LeaseLossExpired}
	servertest.MustResultBytes(t, h.Call(public.MethodWorkerLeaseLost, public.WorkerLeaseLostParams{Loss: loss}))
	current, err := h.Store.GetWorkSession(context.Background(), successorID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != model.WorkSessionStatusActive || current.Metadata["lease_execution_id"] != second.ExecutionID || current.BaselineGitSHA != "baseline" || current.Metadata["lineage"] != "preserved" {
		t.Fatalf("late loss changed successor: %+v", current)
	}
	// A mismatched echo must not close a current session.
	loss.ExecutionID = second.ExecutionID
	loss.Lease.Token = "wrong-token"
	response := h.Call(public.MethodWorkerLeaseLost, public.WorkerLeaseLostParams{Loss: loss})
	if response.Error == nil {
		t.Fatal("mismatched lease loss was accepted")
	}
	current, err = h.Store.GetWorkSession(context.Background(), successorID)
	if err != nil || current.Status != model.WorkSessionStatusActive {
		t.Fatal("mismatched loss closed successor")
	}
}
func TestWorkerHeartbeatReportsExactOwnerLoss(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	var healthy coreworker.HeartbeatResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_heartbeat", nil)), &healthy); err != nil {
		t.Fatal(err)
	}
	if !healthy.OK || len(healthy.LostLeases) != 0 {
		t.Fatal("healthy holder revoked")
	}
	if _, err := h.TaskSvc.Claim(context.Background(), id, "foreign"); err != nil {
		t.Fatal(err)
	}
	var lost coreworker.HeartbeatResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_heartbeat", nil)), &lost); err != nil {
		t.Fatal(err)
	}
	if !lost.OK || len(lost.LostLeases) != 1 || lost.LostLeases[0].ExecutionID != lease.ExecutionID || lost.LostLeases[0].TaskID != id || lost.LostLeases[0].Lease.Token != lease.LeaseToken || lost.LostLeases[0].Reason != executor.LeaseLossOwnerMismatch {
		t.Fatalf("heartbeat lost structured identity: %+v", lost)
	}
}

func TestUpgradedWorkerWriteRequiresExecutionBinding(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	if _, err := h.TaskSvc.Claim(context.Background(), id, servertest.WorkerID); err != nil {
		t.Fatal(err)
	}
	// Bypass the upgraded harness's identity carriage intentionally.
	response := h.StdioClient.Call("worker_progress", daemonproto.WorkerProgressParams{LeaseToken: lease.LeaseToken, Percentage: 1, Message: "missing binding"})
	if response.Error == nil || response.Error.Code != public.CodeLeaseLost {
		t.Fatal("upgraded write without captured execution binding was accepted")
	}
}

func TestWorkerAuthorityReadFailureFailsClosed(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.DB().Close(); err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{TaskID: id, ExecutionID: lease.ExecutionID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
	ctx := executor.WithLeaseBinding(context.Background(), binding)
	response := h.Call("worker_progress", daemonproto.WorkerProgressParams{WorkerExecutionBinding: public.BindingFromContext(ctx), LeaseToken: lease.LeaseToken, Message: "unknown authority"})
	err := cli.MapPluginWorkerError(ctx, response.Error)
	var loss *executor.LeaseLostError
	if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable {
		t.Fatalf("unable to evaluate authority did not fail closed: %v", err)
	}
}

func TestAcknowledgedLeaseLossStopsHeartbeatReplay(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	if _, err := h.TaskSvc.Claim(context.Background(), taskID, "foreign-owner"); err != nil {
		t.Fatal(err)
	}
	var before coreworker.HeartbeatResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_heartbeat", nil)), &before); err != nil {
		t.Fatal(err)
	}
	if len(before.LostLeases) != 1 {
		t.Fatalf("pending loss positive control=%d", len(before.LostLeases))
	}
	loss := before.LostLeases[0]
	servertest.MustResultBytes(t, h.Call(public.MethodWorkerLeaseLost, public.WorkerLeaseLostParams{Loss: loss}))
	var after coreworker.HeartbeatResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_heartbeat", nil)), &after); err != nil {
		t.Fatal(err)
	}
	if len(after.LostLeases) != 0 {
		t.Fatalf("acknowledged lease loss replayed forever: %d", len(after.LostLeases))
	}
	// Settling the heartbeat capture must not reopen its write authority.
	refused := h.Call("worker_progress", daemonproto.WorkerProgressParams{WorkerExecutionBinding: public.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &loss.Lease}, LeaseToken: lease.LeaseToken})
	if refused.Error == nil || refused.Error.Code != public.CodeLeaseLost {
		t.Fatal("settled lost capture admitted progress")
	}
}

func TestWorkerAckPreservesForeignOwnerRefusal(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	if _, err := h.TaskSvc.Claim(context.Background(), id, "foreign"); err != nil {
		t.Fatal(err)
	}
	response := h.Call("worker_ack", daemonproto.LeaseTokenParams{LeaseToken: lease.LeaseToken})
	if response.Error == nil || response.Error.Code != public.CodeLeaseLost {
		t.Fatalf("foreign ack was not lease loss: %+v", response.Error)
	}
	current, err := h.TaskSvc.Get(context.Background(), id)
	if err != nil || current.ClaimedBy != "foreign" {
		t.Fatal("foreign ack changed claimant")
	}
}

func TestWorkerGateEvaluationInvalidInput(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	servertest.MustResultBytes(t, h.Call("worker_ack", daemonproto.LeaseTokenParams{LeaseToken: lease.LeaseToken}))
	response := h.Call("worker_gate_evaluation", daemonproto.WorkerGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: id}})
	if response.Error == nil || response.Error.Code != "INVALID_PARAMS" {
		t.Fatalf("invalid gate evaluation mapped as internal: %+v", response.Error)
	}
}

// These session fixtures model a rooted dispatcher and worker. An unrooted
// registration is covered independently and preserves its empty acquired authority.
func registerSessionRootWorker(t *testing.T, h *servertest.WorkerHarness, workspaceKind ...string) {
	t.Helper()
	identity := servertest.WorkerIdentity()
	identity.Labels = map[string]string{coreworker.ProjectRootLabel: h.Root}
	if len(workspaceKind) != 0 {
		identity.Labels[public.ExternalEffectWorkspaceKindLabel] = workspaceKind[0]
	}
	response := h.Call("worker_register", hostRegisterParams{Identity: identity})
	var registration coreworker.RegisterResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, response), &registration); err != nil {
		t.Fatal(err)
	}
	if !registration.Accepted || registration.WorkerID != servertest.WorkerID {
		t.Fatalf("rooted session worker registration = %+v", registration)
	}
}

func TestUnrootedWorkerAdmitsBootRootSessionBinding(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t) // Empty acquisition root must never become the boot root.
	taskID := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
	session, err := h.Store.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID: "dispatcher", TaskID: taskID, RepoRoot: h.Root, ExecutionSource: "daemon",
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{
		TaskSpec:       json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, session.ID)),
		RequiredEngine: "claude",
	})
	if _, err := h.Store.DB().Exec(`UPDATE task_queue SET task_spec=? WHERE task_id=?`, []byte(payload), taskID); err != nil {
		t.Fatal(err)
	}
	response := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if response.Error != nil {
		t.Fatalf("supported unrooted session binding refused: %+v", response.Error)
	}
	var lease public.WorkerLeaseResult
	if err := json.Unmarshal(response.Result, &lease); err != nil {
		t.Fatal(err)
	}
	bound, err := h.Store.GetWorkSession(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	root, present := bound.Metadata["lease_root"]
	if !present || root != "" || bound.RepoRoot != h.Root || bound.Status != model.WorkSessionStatusActive || bound.Metadata["lease_execution_id"] != lease.ExecutionID || bound.Metadata["lease_queue_row_id"] != lease.LeaseToken || bound.Metadata["lease_generation"] != lease.LeaseGeneration {
		t.Fatalf("unrooted binding rewrote provenance or acquired authority: %+v", bound)
	}
}
