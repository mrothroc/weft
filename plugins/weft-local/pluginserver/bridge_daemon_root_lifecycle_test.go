package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func rootRequest(t *testing.T, params any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func rootGrant(t *testing.T, b *daemonWorkerBackend, store *sqlite.SQLiteStore, registrationRoot, rowRoot, sessionID string) coreproto.WorkerLeaseResult {
	t.Helper()
	registration := rootRequest(t, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "root-holder", Labels: map[string]string{worker.ProjectRootLabel: registrationRoot}}})
	if _, err := b.handleRegister(t.Context(), registration); err != nil {
		t.Fatal(err)
	}
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "root lifecycle"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := b.ownerTaskSvc().Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "root grant", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	spec := json.RawMessage(`{}`)
	if sessionID != "" {
		spec = rootRequest(t, map[string]any{"context": map[string]any{"extra": map[string]string{"work_session_id": sessionID}}})
	}
	if err = enqueue.NewSQLiteEnqueuer(store.DB()).Enqueue(t.Context(), mcp.LocalQueueSpec{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: rowRoot, RequiredEngine: "engine", TaskSpec: spec}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
	if err != nil {
		t.Fatal("root admission failed to grant:", err)
	}
	var lease coreproto.WorkerLeaseResult
	if err = json.Unmarshal(raw, &lease); err != nil || lease.TaskID != task.ID || lease.LeaseGeneration == "" {
		t.Fatalf("invalid issued grant: %+v %v", lease, err)
	}
	return lease
}

func rootBinding(lease coreproto.WorkerLeaseResult) coreproto.WorkerExecutionBinding {
	return coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
}

func TestRootedWorkerUnscopedLeaseLifecycle(t *testing.T) {
	t.Parallel()
	testRootLeaseLifecycle(t, false)
}
func TestUnrootedWorkerScopedLeaseLifecycle(t *testing.T) {
	t.Parallel()
	testRootLeaseLifecycle(t, true)
}

func testRootLeaseLifecycle(t *testing.T, unrooted bool) {
	for _, stage := range []string{"complete", "restart"} {
		t.Run(stage, func(t *testing.T) {
			store, root := newEscalateCrashStore(t)
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(filepath.Dir(root), link); err != nil {
				t.Fatal(err)
			}
			boot := filepath.Join(link, filepath.Base(root))
			registered, queued := boot, ""
			if unrooted {
				registered, queued = "", boot
			}
			b := newEscalateCrashBackend(t, store, boot)
			lease := rootGrant(t, b, store, registered, queued, "")
			binding := rootBinding(lease)
			raw, err := b.handleRenew(t.Context(), rootRequest(t, binding))
			if err != nil {
				t.Fatal("root-compatible renewal refused:", err)
			}
			var ack worker.LeaseRenewal
			if err = json.Unmarshal(raw, &ack); err != nil || ack.Lease != *binding.Lease || !ack.ExpiresAt.After(ack.ServerTime) {
				t.Fatal("root renewal lacked matching authority")
			}
			if stage == "complete" {
				if _, err = b.handleExecutionLock(t.Context(), rootRequest(t, daemonproto.LockParams{WorkerExecutionBinding: binding, TaskID: lease.TaskID, LockerID: "root-holder"})); err != nil {
					t.Fatal("root-compatible lock refused:", err)
				}
			}
			if _, err = b.handleAck(t.Context(), rootRequest(t, daemonproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken})); err != nil {
				t.Fatal(err)
			}
			if _, err = b.handleProgress(t.Context(), rootRequest(t, daemonproto.WorkerProgressParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Percentage: 25, Message: "root lifecycle progress"})); err != nil {
				t.Fatal("root-compatible mutation refused:", err)
			}
			pulseRaw, err := b.handleHeartbeat(t.Context(), nil)
			var pulse worker.HeartbeatResponse
			if err != nil || json.Unmarshal(pulseRaw, &pulse) != nil || !pulse.OK || len(pulse.LostLeases) != 0 {
				t.Fatalf("root-compatible heartbeat invented loss: %+v %v", pulse, err)
			}
			cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}, RequiredEngine: "engine"})
			bound := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: *binding.Lease})
			if err = sqlite.NewLeaseCheckpointStore(b.ownerLeaser()).SaveCheckpoint(bound, cp); err != nil {
				t.Fatal("root checkpoint refused:", err)
			}
			if stage == "restart" {
				runRootCheckpointResume(t, store, boot, registered, cp)
			} else {
				complete := rootRequest(t, coreproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken})
				if _, err = b.handleComplete(t.Context(), complete); err != nil {
					t.Fatal("root-compatible completion refused:", err)
				}
				if _, err = b.handleComplete(t.Context(), complete); err != nil {
					t.Fatal("root-compatible terminal receipt refused:", err)
				}
				if err = sqlite.NewLeaseCheckpointStore(b.ownerLeaser()).DeleteCheckpoint(bound, lease.TaskID); err != nil {
					t.Fatal("root-compatible confirmed cleanup refused:", err)
				}
				if _, err = b.handleExecutionUnlock(t.Context(), rootRequest(t, daemonproto.LockParams{WorkerExecutionBinding: binding, TaskID: lease.TaskID, LockerID: "root-holder"})); err != nil {
					t.Fatal("root-compatible confirmed unlock refused:", err)
				}
			}
			var rowRoot, status string
			var generation int64
			wantRoot := storage.CanonicalQueueRoot(queued)
			if err = store.DB().QueryRow(`SELECT project_root,status,lease_generation FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&rowRoot, &status, &generation); err != nil || rowRoot != wantRoot || status != "completed" || generation != 1 {
				t.Fatalf("root lifecycle changed root/grant or missed completion: root=%q (want %q) status=%q generation=%d err=%v", rowRoot, wantRoot, status, generation, err)
			}
			if _, err = sqlite.NewSQLiteCheckpointStore(store.DB()).LoadCheckpoint(t.Context(), lease.TaskID); err == nil {
				t.Fatal("root lifecycle left confirmed checkpoint")
			}
		})
	}
}

func runRootCheckpointResume(t *testing.T, store *sqlite.SQLiteStore, boot, registered string, cp executor.GateCheckpoint) {
	t.Helper()
	b := newEscalateCrashBackend(t, store, boot)
	var grants, gates, engines atomic.Int32
	clock := &renewalClock{now: time.Now().UTC()}
	bridge := &renewalLoopBridge{b, clock, &grants, make(chan time.Time, 8), make(chan time.Time, 8), nil}
	loop := worker.NewWorkerLoop(bridge, bridge, bridge, func(string) (executor.RuntimeEngine, error) { engines.Add(1); return nil, nil }, renewalWorkspace{boot}, resumeCountingGates{&gates}, worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "root-holder", Labels: map[string]string{worker.ProjectRootLabel: registered}}, 1, time.Millisecond, time.Millisecond)
	deleted := make(chan struct{}, 1)
	loop.SetCheckpointStore(scopedResumeCheckpoints{sqlite.NewSQLiteCheckpointStore(store.DB()), b, deleted})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lost := make(chan executor.LeaseLoss, 1)
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
		select {
		case lost <- loss:
		default:
		}
		cancel()
	})
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("root resume did not stop")
		}
	}()
	select {
	case <-deleted:
	case loss := <-lost:
		t.Fatalf("root-compatible restart lost authority: %+v", loss)
	case <-time.After(5 * time.Second):
		t.Fatal("root-compatible resume failed to complete")
	}
	if gates.Load() != 1 || engines.Load() != 0 || grants.Load() != 0 {
		t.Fatalf("restart duplicated grant/engine or missed gate: %d %d %d", grants.Load(), engines.Load(), gates.Load())
	}
}

func TestUnscopedRegistrationResumeSessionBinding(t *testing.T) {
	t.Parallel()
	for _, sessionKind := range []string{"sessionless", "unscoped-session", "rooted-session"} {
		sessionful := sessionKind != "sessionless"
		for _, scopedRow := range []bool{false, true} {
			name := sessionKind
			if scopedRow {
				name += "/scoped-row"
			} else {
				name += "/unscoped-row"
			}
			t.Run(name, func(t *testing.T) {
				store, boot := newEscalateCrashStore(t)
				b := newEscalateCrashBackend(t, store, boot)
				// Seed the task first so an explicitly referenced session has exact task identity.
				register := rootRequest(t, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "root-holder"}})
				if _, err := b.handleRegister(t.Context(), register); err != nil {
					t.Fatal(err)
				}
				project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "session binding"})
				if err != nil {
					t.Fatal(err)
				}
				task, err := b.ownerTaskSvc().Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "unrooted session", Status: "todo"})
				if err != nil {
					t.Fatal(err)
				}
				unrelated, err := store.BeginWorkSession(t.Context(), model.BeginWorkSession{AgentID: "other", TaskID: task.ID, RepoRoot: boot, ExecutionSource: "daemon"})
				if err != nil {
					t.Fatal(err)
				}
				var sessionID string
				sessionRoot := ""
				if sessionKind == "rooted-session" {
					sessionRoot = boot
				}
				if sessionful {
					ws, err := store.BeginWorkSession(t.Context(), model.BeginWorkSession{AgentID: "dispatcher", TaskID: task.ID, RepoRoot: sessionRoot, ExecutionSource: "daemon"})
					if err != nil {
						t.Fatal(err)
					}
					sessionID = ws.ID
				}
				rowRoot := ""
				if scopedRow {
					rowRoot = boot
				}
				spec := rootRequest(t, map[string]any{"context": map[string]any{"extra": map[string]string{"work_session_id": sessionID}}})
				if err = enqueue.NewSQLiteEnqueuer(store.DB()).Enqueue(t.Context(), mcp.LocalQueueSpec{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: rowRoot, RequiredEngine: "engine", TaskSpec: spec}); err != nil {
					t.Fatal(err)
				}
				raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
				if err != nil {
					t.Fatal("acquisition-root-mismatch in fresh session binding:", err)
				}
				var lease coreproto.WorkerLeaseResult
				if err = json.Unmarshal(raw, &lease); err != nil {
					t.Fatal(err)
				}
				binding := rootBinding(lease)
				if _, err = b.handleAck(t.Context(), rootRequest(t, daemonproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken})); err != nil {
					t.Fatal(err)
				}
				b.mu.Lock()
				capture := b.executions[lease.ExecutionID]
				b.mu.Unlock()
				if capture.root != "" || capture.sessionID != sessionID {
					t.Fatalf("acquisition-root-mismatch: capture root=%q session=%q", capture.root, capture.sessionID)
				}
				if sessionful {
					ws, err := store.GetWorkSession(t.Context(), sessionID)
					if err != nil {
						t.Fatal(err)
					}
					root, present := ws.Metadata["lease_root"]
					if !present || root != "" || ws.RepoRoot != sessionRoot {
						t.Fatal("acquisition-root-mismatch: persisted session used boot root")
					}
				}
				cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: task.ID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
				if err = sqlite.NewSQLiteCheckpointStore(store.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
					t.Fatal(err)
				}
				runRootSessionResumeLoss(t, store, boot, cp, binding, sessionful)

				if sessionful {
					ws, err := store.GetWorkSession(t.Context(), sessionID)
					if err != nil || ws.Status != model.WorkSessionStatusCancelled {
						t.Fatal("empty-root loss did not close exact session")
					}
				}
				ws, err := store.GetWorkSession(t.Context(), unrelated.ID)
				if err != nil || ws.Status != model.WorkSessionStatusActive {
					t.Fatal("sessionless/empty-root loss closed unrelated boot-root session")
				}
			})
		}
	}
}

// rootSessionBridge keeps the real renewal and session-loss RPC path wired.
type rootSessionBridge struct{ *renewalLoopBridge }

func (b *rootSessionBridge) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	raw, err := json.Marshal(coreproto.WorkerLeaseLostParams{Loss: loss})
	if err != nil {
		return err
	}
	_, err = b.b.handleLeaseLost(ctx, raw)
	return err
}

type rootSessionGate struct{ entered chan executor.LeaseBinding }

func (g rootSessionGate) RunGates(ctx context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	select {
	case g.entered <- binding:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func runRootSessionResumeLoss(t *testing.T, store *sqlite.SQLiteStore, boot string, cp executor.GateCheckpoint, binding coreproto.WorkerExecutionBinding, evict bool) {
	t.Helper()
	after := newEscalateCrashBackend(t, store, boot)
	var grants, engines atomic.Int32
	clock := &renewalClock{now: time.Now().UTC()}
	bridge := &rootSessionBridge{&renewalLoopBridge{after, clock, &grants, make(chan time.Time, 8), make(chan time.Time, 8), nil}}
	entered := make(chan executor.LeaseBinding, 1)
	loop := worker.NewWorkerLoop(bridge, bridge, bridge, func(string) (executor.RuntimeEngine, error) { engines.Add(1); return nil, nil }, renewalWorkspace{boot}, rootSessionGate{entered}, worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "root-holder"}, 1, time.Millisecond, time.Millisecond)
	base := sqlite.NewSQLiteCheckpointStore(store.DB())
	loop.SetCheckpointStore(scopedResumeCheckpoints{base, after, make(chan struct{}, 1)})
	lost := make(chan executor.LeaseLoss, 1)
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
		select {
		case lost <- loss:
		default:
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("unscoped resumed loop failed to stop")
		}
	}()
	select {
	case resumed := <-entered:
		if resumed.ExecutionID != binding.ExecutionID || resumed.Lease != *binding.Lease {
			t.Fatal("resume changed exact session identity")
		}
	case loss := <-lost:
		t.Fatalf("acquisition-root-mismatch in wired resume: %+v", loss)
	case <-time.After(5 * time.Second):
		t.Fatal("unscoped session resume never reached gate")
	}
	after.mu.Lock()
	capture := after.executions[cp.ExecutionID]
	if evict {
		delete(after.executions, cp.ExecutionID)
	}
	after.mu.Unlock()
	if capture.root != "" {
		t.Fatal("acquisition-root-mismatch: restart capture used boot root")
	}
	cancel()
	select {
	case loss := <-lost:
		if loss.Reason != executor.LeaseLossCancelled || loss.ExecutionID != cp.ExecutionID {
			t.Fatal("resumed cancellation lost session identity")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resumed cancellation not observed")
	}
	if grants.Load() != 0 || engines.Load() != 0 {
		t.Fatal("session rebind issued a new grant or engine invocation")
	}
	retained, err := base.LoadCheckpoint(t.Context(), cp.TaskID)
	if err != nil || retained.ExecutionID != cp.ExecutionID {
		t.Fatal("session loss destroyed recovery")
	}
}
