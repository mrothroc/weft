package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	hostexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Only read-side admission and hydration failure are controlled here. Reserve,
// bind, acceptance and release all reach the real provider through its protocol.
type preparationOwnershipFixture struct {
	*dispatchMCPTestHarness
	taskID        string
	grant         daemonproto.WorkSessionReserveResult
	reserve       daemonproto.WorkSessionReserveParams
	beforeRelease func(daemonproto.WorkSessionReleaseParams)
	releases      int
}

func newPreparationOwnershipFixture(t *testing.T) *preparationOwnershipFixture {
	t.Helper()
	h := newDispatchMCPTestHarness(t)
	f := &preparationOwnershipFixture{dispatchMCPTestHarness: h, taskID: h.seedTask(t, "preparation-ownership", model.TaskStatusEscalated)}
	return f
}

func (f *preparationOwnershipFixture) Get(ctx context.Context, id string) (*dispatch.DispatchTask, error) {
	task, err := f.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	return &dispatch.DispatchTask{ID: task.ID, Status: string(task.Status)}, nil
}
func (*preparationOwnershipFixture) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "simple-pipeline", nil
}
func (*preparationOwnershipFixture) ReopenForRedispatch(context.Context, string, string, string) error {
	return errors.New("unexpected unfenced reopen")
}
func (*preparationOwnershipFixture) RestoreEscalated(context.Context, string, string) error {
	return errors.New("unexpected unfenced restore")
}
func (*preparationOwnershipFixture) EscalatedState() string { return "escalated" }
func (*preparationOwnershipFixture) Hydrate(context.Context, map[string]any) (*hostexecutor.Quest, error) {
	return nil, errors.New("injected preparation hydration failure")
}
func (f *preparationOwnershipFixture) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return []*escalation.Escalation{{ID: "preparation-escalation", TaskID: f.taskID, ExecutorName: "codex"}}, nil
}
func (*preparationOwnershipFixture) ResolveEscalation(context.Context, string, string, string) (*escalation.Escalation, error) {
	return nil, errors.New("unexpected escalation resolution")
}
func (*preparationOwnershipFixture) LastConsumerPulse(context.Context, string) (hostproto.WorkerLivenessResult, error) {
	now := time.Now().UTC()
	return hostproto.WorkerLivenessResult{Found: true, LastSeen: &now}, nil
}
func (*preparationOwnershipFixture) ProviderName() string { return "weft-local" }

func (f *preparationOwnershipFixture) invoke(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == daemonproto.MethodWorkSessionRelease {
		p, err := daemonproto.DecodeWorkSessionReleaseParams(raw)
		if err != nil {
			return nil, err
		}
		f.releases++
		if f.beforeRelease != nil {
			f.beforeRelease(p)
		}
	}
	response := f.Call(method, raw)
	result, err := hostproto.DecodeDaemonResponse(method, &response)
	if method == daemonproto.MethodWorkSessionReserve && err == nil {
		f.reserve, err = daemonproto.DecodeWorkSessionReserveParams(raw)
		if err == nil {
			f.grant, err = daemonproto.DecodeWorkSessionReserveResult(result)
		}
	}
	return result, err
}

func (f *preparationOwnershipFixture) prepare(t *testing.T) error {
	t.Helper()
	resolver, err := process.NewProcessResolver(t.Context(), f.root, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
	if err != nil {
		t.Fatal(err)
	}
	queue := mcp.NewProtocolEnqueuer(f.invoke, func() []string { return []string{"codex"} })
	svc := dispatch.NewService(dispatch.Deps{ProjectRoot: f.root, Enqueuer: queue, ProcessResolver: resolver, Hydration: &dispatch.DispatchDeps{Lifecycle: f, Hydrator: f}, EscalationProvider: f, ConsumerLiveness: f})
	p, err := svc.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.taskID, Model: "fixture-model"}, dispatch.ConfigSnapshot{})
	if p != nil {
		p.FinalizeSession(t.Context())
		t.Fatal("failed hydration returned a prepared dispatch")
	}
	if err == nil || !strings.Contains(err.Error(), "injected preparation hydration failure") || f.releases != 1 {
		t.Fatalf("host preparation did not reach conditional cleanup: err=%v releases=%d", err, f.releases)
	}
	return err
}

func preparationOwnershipRead[T any](t *testing.T, f *preparationOwnershipFixture, method string, params any) T {
	t.Helper()
	response := f.Call(method, params)
	raw, err := hostproto.DecodeDaemonResponse(method, &response)
	if err != nil {
		t.Fatalf("provider %s failed: %v", method, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *preparationOwnershipFixture) bind(t *testing.T, accept bool) daemonproto.DispatchLifecycleBinding {
	t.Helper()
	g := f.grant
	b := daemonproto.DispatchLifecycleBinding{AuthorityID: "preparation-peer", Scope: f.root, AdmissionKey: "peer-key", ProviderAdmissionKey: "peer-key", RunID: "peer-run", InputDigest: strings.Repeat("a", 64), TaskID: f.taskID, EscalationID: "preparation-escalation", SessionID: g.SessionID, PreparationID: g.PreparationID, RepoRoot: f.root}
	opened := preparationOwnershipRead[daemonproto.DispatchLifecycleOpenResult](t, f, daemonproto.MethodDispatchLifecycleOpen, daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: b, Generation: "1", ClaimID: "peer-claim", OwnershipToken: g.OwnershipToken, ExpectedProviderNamespace: g.ProviderNamespace})
	if !accept {
		return b
	}
	actor, reason := hostproto.RedispatchClaimant, "preparation ownership interleaving"
	command := daemonproto.DispatchLifecycleCommand{Kind: "reopen", Actor: &actor, Reason: &reason}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(b, command)
	if err != nil {
		t.Fatal(err)
	}
	preparationOwnershipRead[daemonproto.DispatchLifecycleApplyResult](t, f, daemonproto.MethodDispatchLifecycleApply, daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: b, Handle: opened.Handle, EffectID: "peer-reopen", CommandDigest: digest, Command: command, ExpectedProviderNamespace: g.ProviderNamespace})
	spec, err := json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]string{"work_session_id": g.SessionID}}})
	if err != nil {
		t.Fatal(err)
	}
	run := executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Now().UTC()}
	body, err := json.Marshal(dispatch.EnqueueRequest{AdmissionKey: b.ProviderAdmissionKey, Run: run, TaskID: f.taskID, TaskSpec: spec, RequiredEngine: "codex", Labels: map[string]string{"project_root": f.root}, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m", WorkspaceMode: "worktree"}})
	if err != nil {
		t.Fatal(err)
	}
	digest, err = daemonproto.DispatchRequestDigest(body)
	if err != nil {
		t.Fatal(err)
	}
	out := preparationOwnershipRead[hostproto.EnqueueResult](t, f, hostproto.MethodEnqueue, hostproto.EnqueueParams{RunContractVersion: 1, Request: body, AvailableExecutors: []string{"codex"}, ExpectedDedupNamespaceID: g.ProviderNamespace, LifecycleBinding: &b, LifecycleHandle: &opened.Handle, AcceptanceEffectID: "peer-acceptance", RequestDigest: digest, SessionOwnershipToken: g.OwnershipToken})
	if out.LifecycleReceipt == nil || out.LifecycleReceipt.Kind != "acceptance" || out.RunAdmission.RunID != b.RunID {
		t.Fatal("peer did not obtain real acceptance receipt")
	}
	return b
}

func requirePreparationOwnershipRefusal(t *testing.T, err error) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindSessionOwnership {
		t.Errorf("cleanup refusal kind=%v; want session_ownership_mismatch", err)
	}
}

func (f *preparationOwnershipFixture) requireSession(t *testing.T, id string, status model.WorkSessionStatus) {
	t.Helper()
	ws, err := f.store.GetWorkSession(t.Context(), id)
	if err != nil || ws.Status != status {
		t.Errorf("session survival: status must remain %s; err=%v", status, err)
	}
}

func TestRedispatchPreparationCleanupAfterProviderTransfer(t *testing.T) {
	for _, state := range []string{"bound", "transferred"} {
		t.Run(state, func(t *testing.T) {
			f := newPreparationOwnershipFixture(t)
			var binding daemonproto.DispatchLifecycleBinding
			// Commit the provider peer's handoff after the host has read release
			// authority, but before that stale release enters the provider writer.
			f.beforeRelease = func(p daemonproto.WorkSessionReleaseParams) {
				if p.PreparationID != f.grant.PreparationID || p.SessionID != f.grant.SessionID || p.OwnershipToken != f.grant.OwnershipToken || p.ExpectedProviderNamespace != f.grant.ProviderNamespace {
					t.Fatal("host cleanup changed original release authority")
				}
				binding = f.bind(t, state == "transferred")
			}
			err := f.prepare(t)
			requirePreparationOwnershipRefusal(t, err)
			f.requireSession(t, binding.SessionID, model.WorkSessionStatusActive)
			var gotState, run string
			if err := f.store.DB().QueryRow(`SELECT state,COALESCE(run_id,'') FROM dispatch_session_reservations WHERE preparation_id=?`, binding.PreparationID).Scan(&gotState, &run); err != nil {
				t.Fatal(err)
			}
			if gotState != state || run != binding.RunID {
				t.Errorf("provider handoff changed: state=%s run=%s; want %s/%s", gotState, run, state, binding.RunID)
			}
		})
	}
}

func TestRedispatchPreparationReleasedSuccessorIndependent(t *testing.T) {
	for _, attempt := range []string{"old-release-replay", "old-token-for-successor"} {
		t.Run(attempt, func(t *testing.T) {
			f := newPreparationOwnershipFixture(t)
			if err := f.prepare(t); err == nil || !strings.Contains(err.Error(), "injected preparation hydration failure") {
				t.Fatalf("initial preparation error=%v; want injected hydration failure", err)
			}
			old := f.grant
			f.requireSession(t, old.SessionID, model.WorkSessionStatusAbandoned)
			f.beforeRelease = func(current daemonproto.WorkSessionReleaseParams) {
				next := f.grant
				if next.PreparationID == old.PreparationID || next.SessionID == old.SessionID || next.OwnershipToken == old.OwnershipToken {
					t.Fatal("successor reused old preparation, session or token")
				}
				p := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: old.PreparationID, SessionID: old.SessionID, OwnershipToken: old.OwnershipToken, ExpectedProviderNamespace: old.ProviderNamespace}
				if attempt == "old-token-for-successor" {
					p.PreparationID, p.SessionID = next.PreparationID, next.SessionID
				}
				response := f.Call(daemonproto.MethodWorkSessionRelease, p)
				_, err := hostproto.DecodeDaemonResponse(daemonproto.MethodWorkSessionRelease, &response)
				if attempt == "old-token-for-successor" {
					requirePreparationOwnershipRefusal(t, err)
				} else if err != nil {
					t.Errorf("old release replay refused: %v", err)
				}
				f.requireSession(t, next.SessionID, model.WorkSessionStatusActive)
				replay := preparationOwnershipRead[daemonproto.WorkSessionReserveResult](t, f, daemonproto.MethodWorkSessionReserve, f.reserve)
				if replay.State != "reserved" || replay.PreparationID != current.PreparationID || replay.SessionID != next.SessionID || replay.OwnershipToken != next.OwnershipToken {
					t.Error("successor reservation ownership changed")
				}
			}
			f.releases = 0
			err := f.prepare(t)
			var pe *transport.ProtocolError
			if errors.As(err, &pe) {
				t.Errorf("successor's own host cleanup refused: %s", pe.ErrorKind())
			}
			f.requireSession(t, f.grant.SessionID, model.WorkSessionStatusAbandoned)
		})
	}
}
