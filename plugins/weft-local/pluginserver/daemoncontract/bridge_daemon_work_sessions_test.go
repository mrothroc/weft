package daemoncontract_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	hostexecutor "wefthq.dev/weft/internal/executor"
	hostmcp "wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestDaemonWorkSessionsTerminalStatus(t *testing.T) {
	testDaemonWorkSessionsTerminalStatus(t, true)
}
func TestDaemonWorkSessionsUnrootedTerminalStatus(t *testing.T) {
	testDaemonWorkSessionsTerminalStatus(t, false)
}
func testDaemonWorkSessionsTerminalStatus(t *testing.T, rooted bool) {
	home := t.TempDir()
	for key, value := range map[string]string{"HOME": home, "USERPROFILE": home, "WEFT_HOME": filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR": filepath.Join(home, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "cache")} {
		t.Setenv(key, value)
	}
	for _, outcome := range []string{"completed", "blocked"} {
		t.Run(outcome, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			if rooted {
				registerSessionWorker(t, h)
			} else {
				registerTestWorker(h, t)
			}
			ctx := context.Background()
			id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
			ws, _, err := service.NewWorkSessionService(h.Store).BeginOrResume(ctx, model.BeginWorkSession{AgentID: "daemon:enqueue", TaskID: id, RepoRoot: h.Root, ExecutionSource: "daemon.enqueue"})
			if err != nil {
				t.Fatal(err)
			}
			spec := json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, ws.ID))
			payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: spec, RequiredEngine: "claude"})
			if _, err := h.Store.DB().Exec("UPDATE task_queue SET task_spec=? WHERE task_id=?", []byte(payload), id); err != nil {
				t.Fatal(err)
			}
			var lease daemonproto.WorkerLeaseResult
			if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})), &lease); err != nil {
				t.Fatal(err)
			}
			servertest.MustResultBytes(t, h.Call("worker_ack", hostproto.LeaseTokenParams{WorkerExecutionBinding: sessionLeaseBinding(lease), LeaseToken: lease.LeaseToken}))
			survivorID := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
			survivor, _, err := service.NewWorkSessionService(h.Store).BeginOrResume(ctx, model.BeginWorkSession{AgentID: "independent", TaskID: survivorID, RepoRoot: h.Root, ExecutionSource: "daemon.enqueue"})
			if err != nil {
				t.Fatal(err)
			}
			survivorBefore, err := json.Marshal(survivor)
			if err != nil {
				t.Fatal(err)
			}
			if lease.TaskID != id || lease.Run.RunID == "" || lease.Run.Lease.Token != lease.LeaseToken || lease.Run.Lease.Generation != lease.LeaseGeneration {
				t.Fatalf("uncorrelated session acquisition %+v", lease)
			}
			if outcome == "completed" {
				servertest.MustResultBytes(t, h.Call("worker_progress", hostproto.WorkerProgressParams{WorkerExecutionBinding: sessionLeaseBinding(lease), LeaseToken: lease.LeaseToken, Percentage: 10, Message: "running"}))
				enterHarnessCheckedWork(t, h, lease.LeaseToken)
				servertest.MustResultBytes(t, h.Call("worker_complete", daemonproto.WorkerCompleteParams{WorkerExecutionBinding: sessionLeaseBinding(lease), LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}}))
			} else {
				servertest.MustResultBytes(t, h.Call("worker_fail", daemonproto.WorkerFailParams{WorkerExecutionBinding: sessionLeaseBinding(lease), LeaseToken: lease.LeaseToken, Reason: "probe failure"}))
			}
			task, err := h.Store.GetTask(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			closed, err := h.Store.GetWorkSession(ctx, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			var queueStatus string
			if err := h.Store.DB().QueryRow("SELECT status FROM task_queue WHERE task_id=?", id).Scan(&queueStatus); err != nil {
				t.Fatal(err)
			}
			reporter := service.NewSDLCProvenanceReporter(h.Store, service.NewSDLCPrerequisitePolicy(), h.Store)
			tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: h.Root, ProvenanceReporter: reporter}, nil)
			count := activeSessionCount(t, tool)
			t.Logf("terminal observable: task=%s queue=%s session=%s daemon active_session_id count=%d", task.Status, queueStatus, closed.Status, count)
			if string(task.Status) != outcome || (queueStatus != "completed" && queueStatus != "failed") || closed.Status != model.WorkSessionStatusEnded || closed.EndedAt == nil || count != 1 {
				t.Fatalf("terminal task retains active work session: task=%s queue=%s session=%s count=%d", task.Status, queueStatus, closed.Status, count)
			}
			survivorAfter, err := h.Store.GetWorkSession(ctx, survivor.ID)
			if err != nil {
				t.Fatal(err)
			}
			survivorBytes, err := json.Marshal(survivorAfter)
			if err != nil {
				t.Fatal(err)
			}
			if string(survivorBytes) != string(survivorBefore) {
				t.Fatalf("terminal changed unrelated session: before=%s after=%s", survivorBefore, survivorBytes)
			}
			assertDaemonSessionSet(t, tool, map[string]string{survivor.ID: survivorID})
		})
	}
	t.Run("redispatch_supersede", func(t *testing.T) {
		h := servertest.NewWorkerHarness(t)
		ctx := context.Background()
		id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
		svc := service.NewWorkSessionService(h.Store)
		old, _, err := svc.BeginOrResume(ctx, model.BeginWorkSession{AgentID: "daemon:enqueue", TaskID: id, RepoRoot: h.Root, ExecutionSource: "daemon.enqueue"})
		if err != nil {
			t.Fatal(err)
		}
		next, _, err := svc.BeginOrResume(ctx, model.BeginWorkSession{AgentID: "daemon:redispatch", TaskID: id, RepoRoot: h.Root, ExecutionSource: "daemon.redispatch", Metadata: map[string]string{"escalation_id": "probe-escalation"}})
		if err != nil {
			t.Fatal(err)
		}
		previous, err := h.Store.GetWorkSession(ctx, old.ID)
		if err != nil {
			t.Fatal(err)
		}
		reporter := service.NewSDLCProvenanceReporter(h.Store, service.NewSDLCPrerequisitePolicy(), h.Store)
		tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: h.Root, ProvenanceReporter: reporter}, nil)
		assertDaemonSessionSet(t, tool, map[string]string{next.ID: id})
		count := activeSessionCount(t, tool)
		t.Logf("terminal observable: same task old=%s replacement=%s distinct=%t daemon active_session_id count=%d", previous.Status, next.Status, old.ID != next.ID, count)
		if old.ID == next.ID || previous.Status != model.WorkSessionStatusAbandoned || previous.Metadata["terminal_reason"] != "superseded" || next.Status != model.WorkSessionStatusActive || count != 1 {
			t.Fatal("superseded session remains active or duplicate active task session")
		}
	})
}

func TestDaemonWorkSessionsLossAfterRedispatch(t *testing.T) {
	testDaemonWorkSessionsLossAfterRedispatch(t, true)
}
func TestDaemonWorkSessionsUnrootedLossAfterRedispatch(t *testing.T) {
	testDaemonWorkSessionsLossAfterRedispatch(t, false)
}
func testDaemonWorkSessionsLossAfterRedispatch(t *testing.T, rooted bool) {
	for _, reason := range []executor.LeaseLossReason{executor.LeaseLossOwnerMismatch, executor.LeaseLossCancelled} {
		for _, lossFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/loss_first_%t", reason, lossFirst), func(t *testing.T) {
				h := servertest.NewWorkerHarness(t)
				// AC 9 legacy control: retain the original session-conflict
				// matrix without asserting that unknown declared debt retires.
				registerLegacyTestWorker(h, t)

				if rooted {
					registerSessionWorker(t, h)
				} else {
					registerTestWorker(h, t)
				}
				ctx := context.Background()
				id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
				svc := service.NewWorkSessionService(h.Store)
				ws, _, err := svc.BeginOrResume(ctx, model.BeginWorkSession{TaskID: id, AgentID: "enqueue", RepoRoot: h.Root, ExecutionSource: "daemon.enqueue"})
				if err != nil {
					t.Fatal(err)
				}
				payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, ws.ID)), RequiredEngine: "claude"})
				if _, err := h.Store.DB().Exec(`UPDATE task_queue SET task_spec=? WHERE task_id=?`, []byte(payload), id); err != nil {
					t.Fatal(err)
				}
				var lease daemonproto.WorkerLeaseResult
				if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})), &lease); err != nil {
					t.Fatal(err)
				}
				loss := executor.LeaseLoss{TaskID: id, ExecutionID: lease.ExecutionID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Reason: reason}
				if lossFirst {
					servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: loss}))
					closed, err := h.Store.GetWorkSession(ctx, ws.ID)
					if err != nil {
						t.Fatal(err)
					}
					want := model.WorkSessionStatusRevoked
					if reason == executor.LeaseLossCancelled {
						want = model.WorkSessionStatusCancelled
					}
					if closed.Status != want || closed.EndedAt == nil || closed.Metadata["lease_loss_reason"] != string(reason) {
						t.Fatalf("wrong exact session closure: %+v", closed)
					}
				}
				fresh, _, err := svc.BeginOrResume(ctx, model.BeginWorkSession{TaskID: id, AgentID: "redispatch", RepoRoot: h.Root, ExecutionSource: "daemon.redispatch", Metadata: map[string]string{"escalation_id": "next"}})
				if err != nil {
					t.Fatal(err)
				}
				response := h.Call(daemonproto.MethodWorkerLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: loss})
				if lossFirst && response.Error != nil {
					t.Fatalf("idempotent loss refused: %v", response.Error)
				}
				if !lossFirst && response.Error == nil {
					t.Fatal("conflicting terminal outcome was accepted")
				}
				old, err := h.Store.GetWorkSession(ctx, ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				want := model.WorkSessionStatusRevoked
				if lossFirst && reason == executor.LeaseLossCancelled {
					want = model.WorkSessionStatusCancelled
				}
				if old.Status != want || old.EndedAt == nil {
					t.Fatalf("wrong exact session closure: %+v", old)
				}
				current, err := h.Store.GetWorkSession(ctx, fresh.ID)
				if err != nil {
					t.Fatal(err)
				}
				if current.Status != model.WorkSessionStatusActive {
					t.Fatal("successor session changed after predecessor loss")
				}
				reporter := service.NewSDLCProvenanceReporter(h.Store, service.NewSDLCPrerequisitePolicy(), h.Store)
				tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: h.Root, ProvenanceReporter: reporter}, nil)
				if count := activeSessionCount(t, tool); count != 1 {
					t.Fatalf("revoked session remains in worker registry active_work_sessions: %d", count)
				}
			})
		}
	}
}

func assertDaemonSessionSet(t *testing.T, tool *hostmcp.WorkerTool, want map[string]string) {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "worker"
	req.Params.Arguments = map[string]any{"action": "list", "view": "registry"}
	result, err := tool.Handle(context.Background(), req)
	if err != nil || result.IsError {
		t.Fatalf("worker registry view failed: %v %+v", err, result)
	}
	var status struct {
		ProvenanceError string `json:"provenance_error"`
		Active          []struct {
			ID     string `json:"active_session_id"`
			TaskID string `json:"task_id"`
		} `json:"active_work_sessions"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &status); err != nil {
		t.Fatal(err)
	}
	if status.ProvenanceError != "" {
		t.Fatalf("worker registry view provenance failed: %s", status.ProvenanceError)
	}
	got := map[string]string{}
	for _, row := range status.Active {
		if row.ID != "" {
			got[row.ID] = row.TaskID
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("worker registry view task/session set differs: got=%v want=%v", got, want)
	}
}

func TestDaemonWorkSessionsLifecycleRPCStatus(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"complete", "fail", "escalate"} {
		t.Run(method, func(t *testing.T) {
			h := newLifecycleTestHarness(t)
			ctx := context.Background()
			id := h.seedReleaseTask(method, "high")
			acquisition := h.schedulerGrant(id)
			sessionID := h.beginSchedulerSession(acquisition)
			command := daemonproto.SchedulerLifecycleCommand{Kind: method}
			switch method {
			case "complete":
				command.Summary = schedulerWirePtr("done")
			case "fail":
				command.Reason = schedulerWirePtr("failed")
			default:
				command.Event = &executor.EscalationEvent{TaskID: id, Question: "human input", Options: []string{"inspect"}}
			}
			if err := h.applyScheduler(acquisition, command); err != nil {
				t.Fatal(err)
			}
			closed, err := h.store.GetWorkSession(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if closed.Status != model.WorkSessionStatusEnded || closed.EndedAt == nil {
				t.Fatal("terminal task retains active work session")
			}
			reporter := service.NewSDLCProvenanceReporter(h.store, service.NewSDLCPrerequisitePolicy(), h.store)
			tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: h.root, ProvenanceReporter: reporter}, nil)
			assertDaemonSessionSet(t, tool, map[string]string{})
		})
	}
}
func TestDaemonWorkSessionsRedispatchRPCStatus(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	id := h.seedReleaseTask("redispatch", "high")
	ns, err := sqlite.NewSQLiteTaskLeaser(h.store.DB(), "fixture", []string{"codex", "engine"}).DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	params := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "first-preparation", ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: id, AgentID: "daemon", ExecutionSource: "redispatch", RepoRoot: h.root, Metadata: map[string]string{"escalation_id": "escalation"}}}
	decode := func(response transport.Response) daemonproto.WorkSessionReserveResult {
		t.Helper()
		r, e := daemonproto.DecodeWorkSessionReserveResult(mustLifecycleResult(t, response))
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	first := decode(h.Call(daemonproto.MethodWorkSessionReserve, params))
	replay := decode(h.Call(daemonproto.MethodWorkSessionReserve, params))
	if first.SessionID != replay.SessionID || first.OwnershipToken != replay.OwnershipToken {
		t.Fatal("reserve replay changed preliminary owner")
	}
	rival := params
	rival.PreparationID = "rival-preparation"
	if response := h.Call(daemonproto.MethodWorkSessionReserve, rival); response.Error == nil || response.Error.ErrorKind() != daemonproto.ErrorKindSessionReserved {
		t.Fatal("rival superseded reserved session")
	}
	release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: first.PreparationID, SessionID: first.SessionID, OwnershipToken: first.OwnershipToken, ExpectedProviderNamespace: ns}
	mustLifecycleResult(t, h.Call(daemonproto.MethodWorkSessionRelease, release))
	next := decode(h.Call(daemonproto.MethodWorkSessionReserve, rival))
	if next.SessionID == first.SessionID {
		t.Fatal("released reservation was revived")
	}
	reporter := service.NewSDLCProvenanceReporter(h.store, service.NewSDLCPrerequisitePolicy(), h.store)
	tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: h.root, ProvenanceReporter: reporter}, nil)
	assertDaemonSessionSet(t, tool, map[string]string{next.SessionID: id})
}

// registerSessionWorker covers rooted registration; unrooted workers are also supported.
func registerSessionWorker(t *testing.T, h *servertest.WorkerHarness) {
	t.Helper()
	servertest.MustResultBytes(t, h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{
		WorkerID: servertest.WorkerID, Engines: []string{"claude", "codex", "engine"}, MaxParallel: 1,
		Labels: map[string]string{coreworker.ProjectRootLabel: h.Root},
	}}))
}
func sessionLeaseBinding(lease daemonproto.WorkerLeaseResult) daemonproto.WorkerExecutionBinding {
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	return daemonproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref}
}

func TestDaemonWorkSessionsBoundTerminalRefusalClosesNothing(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"worker_complete", "worker_fail", "worker_escalate"} {
		for _, authority := range []string{"stale_generation", "wrong_owner", "valid"} {
			t.Run(method+"/"+authority, func(t *testing.T) {
				h := servertest.NewWorkerHarness(t)
				registerSessionWorker(t, h)
				ctx := context.Background()
				id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
				ws, _, err := service.NewWorkSessionService(h.Store).BeginOrResume(ctx, model.BeginWorkSession{TaskID: id, AgentID: "enqueue", RepoRoot: h.Root, ExecutionSource: "daemon.enqueue"})
				if err != nil {
					t.Fatal(err)
				}
				payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, ws.ID)), RequiredEngine: "claude"})
				if _, err := h.Store.DB().Exec(`UPDATE task_queue SET task_spec=? WHERE task_id=?`, []byte(payload), id); err != nil {
					t.Fatal(err)
				}
				var lease daemonproto.WorkerLeaseResult
				if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})), &lease); err != nil {
					t.Fatal(err)
				}
				binding := sessionLeaseBinding(lease)
				servertest.MustResultBytes(t, h.Call("worker_ack", hostproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken}))
				servertest.MustResultBytes(t, h.Call("worker_progress", hostproto.WorkerProgressParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Percentage: 10, Message: "running"}))
				switch authority {
				case "stale_generation":
					if _, err := h.Store.DB().Exec(`UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?`, lease.LeaseToken); err != nil {
						t.Fatal(err)
					}
				case "wrong_owner":
					if _, err := h.Store.DB().Exec(`UPDATE task_queue SET leased_by='replacement' WHERE id=?`, lease.LeaseToken); err != nil {
						t.Fatal(err)
					}
				}
				beforeQueue := boundSessionQueueSnapshot(t, h, lease.LeaseToken)
				beforeTask, err := h.Store.GetTask(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				beforeSession, err := h.Store.GetWorkSession(ctx, ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				var params any
				switch method {
				case "worker_complete":
					params = daemonproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}}
				case "worker_fail":
					params = daemonproto.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Reason: "probe failure"}
				default:
					params = daemonproto.WorkerEscalateParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Event: executor.EscalationEvent{TaskID: id, Reason: executor.EscalationReasonHumanReviewRequest, Question: "inspect", Options: []string{"retry"}}}
				}
				response := h.Call(method, params)
				afterSession, err := h.Store.GetWorkSession(ctx, ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				afterTask, err := h.Store.GetTask(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				var queueStatus string
				if err := h.Store.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&queueStatus); err != nil {
					t.Fatal(err)
				}
				if authority != "valid" {
					if response.Error == nil || response.Error.Code != daemonproto.CodeLeaseLost {
						t.Fatalf("bound authority refusal missing: %+v", response.Error)
					}
					if !reflect.DeepEqual(beforeSession, afterSession) || afterSession.Status != model.WorkSessionStatusActive {
						t.Fatalf("refused bound terminal report closed a session: before=%+v after=%+v", beforeSession, afterSession)
					}
					if !reflect.DeepEqual(beforeTask, afterTask) || queueStatus != "leased" || beforeQueue != boundSessionQueueSnapshot(t, h, lease.LeaseToken) {
						t.Fatalf("refused bound terminal report committed lifecycle: before=%+v after=%+v queue=%s", beforeTask, afterTask, queueStatus)
					}
				} else {
					servertest.MustResultBytes(t, response)
					if afterSession.Status != model.WorkSessionStatusEnded || afterSession.EndedAt == nil || afterTask.Status == beforeTask.Status || queueStatus == "leased" {
						t.Fatalf("valid bound terminal report did not close session: session=%+v task=%s queue=%s", afterSession, afterTask.Status, queueStatus)
					}
				}
			})
		}
	}
}

func TestDaemonWorkSessionsMigratedStatus(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../internal/storage/sqlite/testdata/schema_v53.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	reporter := service.NewSDLCProvenanceReporter(store, service.NewSDLCPrerequisitePolicy(), store)
	tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: "/repair", ProvenanceReporter: reporter}, nil)
	assertDaemonSessionSet(t, tool, map[string]string{"active": "active", "duplicate-new": "duplicate", "old-enqueue": "old-enqueue", "old-redispatch": "old-redispatch"})
}

func boundSessionQueueSnapshot(t *testing.T, h *servertest.WorkerHarness, rowID string) string {
	t.Helper()
	var row string
	if err := h.Store.DB().QueryRow(`SELECT json_object('id',id,'task_id',task_id,'task_spec',hex(task_spec),'status',status,'priority',priority,'leased_at',leased_at,'leased_by',leased_by,'lease_expires_at',lease_expires_at,'project_root',project_root,'created_at',created_at,'terminal_at',terminal_at,'lease_generation',lease_generation) FROM task_queue WHERE id=?`, rowID).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}
