package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	internalmcp "wefthq.dev/weft/internal/mcp"
	internalplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
)

// TestASRedispatchStartStateGuard_RealStdio_ForeignVocabulary closes the gap
// release AQ left open: the anti-coincidence guard in
// aq_anticoincidence_guard_test.go drives the ENQUEUE call site only, so a
// reintroduction of the ADR 0015-deleted start-state override at the REDISPATCH
// call site (buildRedispatchWorkflowSpec) would leave that guard green.
//
// # What it drives
//
// The REAL host redispatch path (`DaemonTool.handleRedispatch` ->
// `buildRedispatchWorkflowSpec` -> `applyPluginStartState`) against the REAL
// weft-local plugin over the REAL stdio transport, under the SAME
// disjoint-vocabulary fixture the enqueue guard uses. Redispatch is the
// historically nastier site: enqueue swallowed a mismatch, redispatch
// MANUFACTURED a start state the worker then refused.
//
// # Real vs harness — read this before trusting an arm
//
// REAL, over the wire: the plugin process and the workflow_start_state ask
// (pluginruntime.NewProtocolWorkflowStartStateResolver), the host-side process
// resolver (process.ProcessResolver, rooted at a bare temp dir plus the provider
// map holding the foreign YAML), and the escalation store
// (internal/daemon/escalation.Store, a real SQLite row the redispatch path reads
// and resolves).
//
// HARNESS, deliberate: the DispatchLifecycle and Hydrator are the suite's
// neutral stubs (aqLifecycle/aqHydrator) and the enqueuer is the recording stub.
// The lifecycle stub needs ONE accommodation beyond the enqueue guard's use:
// loadRedispatchContext admits only a task whose status equals the lifecycle's
// EscalatedState(). asRedispatchLifecycle answers BOTH from the arm's status
// variable, so the admission gate is trivially satisfied and the arm's status is
// exactly what the host forwards to the plugin — which is the variable under
// test. ReopenForRedispatch/RestoreEscalated stay no-ops, as in the enqueue
// guard.
//
// # Why the discriminating arms use the status "todo"
//
// The mutant this guard exists to catch is the old
// `workflowState = recorded if present else task.Status` override. For an arm to
// go RED under it, the plugin's answer and that override must DIFFER, and the
// dispatch must actually GET a lease. A status the plugin neither owns nor finds
// as a state is DECLINED (status_unowned) by mapWorkflowStartState rule 3 — and a
// decline returns from applyPluginStartState BEFORE the override could ever run,
// so such an arm cannot discriminate. The status must therefore be OWNED and
// name no foreign state, so rule 3's fallback answers the definition initial
// ("intake") while the override would copy the status itself onto the lease.
// "todo" is that status.
func TestASRedispatchStartStateGuard_RealStdio_ForeignVocabulary(t *testing.T) {
	homeDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "weft.db")

	// Phase 1: a real project and task, seeded while the foreign vocabulary is
	// NOT visible (see aqSeedRealTask). This is the same fixture shape the
	// enqueue guard uses: the plugin resolves the task's project to the
	// generated default process name, but the tier-1 file below wins inside the
	// loader and reports ITS OWN name, which is what the host compares against.
	_, taskID := aqSeedRealTask(t, homeDir, dbPath)

	// Phase 2: author the foreign vocabulary as the project's tier-1 process.
	foreignRoot := t.TempDir()
	aqWriteForeignProcessFile(t, foreignRoot)

	// Phase 3: ONE live plugin process with the foreign definition visible. The
	// phase-1 spawn was closed before this one started: two processes on one
	// SQLite file is the SQLITE_BUSY flake class.
	transport := spawnStagedWeftLocalAt(t, homeDir, dbPath, foreignRoot)
	router := aqRouterFor(t, transport)
	if taskID == "" {
		t.Fatal("fixture seeding produced an empty task id")
	}

	// Arm (i): no recorded workflow_state, an OWNED status naming no foreign
	// state. Plugin rule 3 answers the definition initial ("intake"); the old
	// override would copy "todo" onto the lease. DISCRIMINATING.
	t.Run("i absent recorded_state: the plugin initial reaches the lease", func(t *testing.T) {
		enqueuer, result := asRedispatchArm(t, router, taskID, "todo", nil)
		asAssertLeaseStartState(t, result, enqueuer, "intake")
	})

	// Arm (ii): a recorded workflow_state that names NO state. mapWorkflowStartState
	// rule 1 requires the recorded state to NAME a state in the definition, so a
	// bogus name falls through to rule 3 and answers "intake"; the old override
	// would write the bogus recorded name onto the lease. DISCRIMINATING, and it
	// discriminates the recorded-metadata branch of the old override rather than
	// its status-fallback branch.
	t.Run("ii recorded_state naming no state: the plugin initial reaches the lease", func(t *testing.T) {
		bogus := "no_such_foreign_state"
		enqueuer, result := asRedispatchArm(t, router, taskID, "todo", &bogus)
		asAssertLeaseStartState(t, result, enqueuer, "intake")
	})

	// Arm (iii): AC 3, ADR 0015 rule 1 proven over the wire. A non-empty
	// recorded_state that names a real non-terminal state wins over a status
	// that names a DIFFERENT real state ("enrichment"), so the lease starts at
	// "broadcast".
	//
	// ⚠️ THIS ARM IS NOT THE ONE THAT DISCRIMINATES THE CALL-SITE MUTATION. The
	// old override also picks the recorded state when it is present and
	// non-empty, so it produces the same start state and this arm would stay
	// GREEN under the mutant. It is here to prove rule 1, not to catch the
	// reintroduction; arms (i) and (ii) are the discriminating arms.
	t.Run("iii recorded_state wins over a status naming another state", func(t *testing.T) {
		recorded := "broadcast"
		enqueuer, result := asRedispatchArm(t, router, taskID, "enrichment", &recorded)
		asAssertLeaseStartState(t, result, enqueuer, "broadcast")
	})
}

// asRedispatchLifecycle is the neutral DispatchLifecycle stub for the redispatch
// arms. Get returns the arm's status, and EscalatedState returns the SAME value
// so loadRedispatchContext's "is this task escalated?" gate is satisfied
// trivially: the arm's variable is the status the host forwards to the plugin,
// not the escalation bookkeeping. ReopenForRedispatch/RestoreEscalated are
// no-ops so a successful arm does not mutate shared fixture state.
type asRedispatchLifecycle struct {
	status string
}

func (l *asRedispatchLifecycle) Get(_ context.Context, taskID string) (*internalmcp.DispatchTask, error) {
	return &internalmcp.DispatchTask{ID: taskID, Status: l.status}, nil
}

func (l *asRedispatchLifecycle) ProjectProcessNameForTask(_ context.Context, _ string) (string, error) {
	return aqForeignProcessName, nil
}

func (l *asRedispatchLifecycle) ReopenForRedispatch(_ context.Context, _, _, _ string) error {
	return nil
}

func (l *asRedispatchLifecycle) RestoreEscalated(_ context.Context, _, _ string) error { return nil }

func (l *asRedispatchLifecycle) EscalatedState() string { return l.status }

// asRedispatchArm drives one full host redispatch through DaemonTool.Handle and
// returns the recording enqueuer (which holds the observable lease) plus the
// tool result. It mirrors aqEnqueueArm's wiring so the two guards resolve the
// workflow through the same real resolver and ask the same real plugin.
//
// recordedState is the escalation's Metadata["workflow_state"]; nil means the
// KEY IS ABSENT (not present-but-empty), which is the distinction the real
// redispatch path preserves with its two-value map read.
func asRedispatchArm(t *testing.T, router *internalplugin.ComponentRouter, taskID, status string, recordedState *string) (*aqRecordingEnqueuer, *gomcp.CallToolResult) {
	t.Helper()

	// A REAL escalation row: handleRedispatch reads it via
	// EscalationProvider.ListPendingEscalations and resolves it on success. A
	// fresh store per arm keeps the rows from interfering (finalizeRedispatch
	// resolves the arm's own row).
	projectRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := escalation.NewStore(filepath.Join(projectRoot, ".weft", "daemon.db"))
	if err != nil {
		t.Fatalf("open escalation store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	metadata := map[string]string{}
	if recordedState != nil {
		metadata["workflow_state"] = *recordedState
	}
	// The escalation must name the engine the escalated run used: redispatch
	// refuses to enqueue a row with no engine, because no worker can lease it.
	// This guard is about start-state resolution, so the row carries the one
	// executor aqTestRegistry registers and the arm stays about the state.
	if _, err := store.CreateEscalation(t.Context(), &escalation.Escalation{
		TaskID:       taskID,
		Question:     "as redispatch guard arm",
		ExecutorName: "test-exec",
		Metadata:     metadata,
	}); err != nil {
		t.Fatalf("seed escalation row: %v", err)
	}

	enqueuer := newAQRecordingEnqueuer()

	// The host-side process resolver is rooted at a BARE temp directory on
	// purpose, exactly as in aqEnqueueArm: the foreign file lives in foreignRoot
	// (visible to the PLUGIN through WEFT_PROJECT_ROOT), so the host root must
	// not contain it or ProcessResolver.Resolve would hard-error on the name
	// mismatch.
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		aqForeignProcessName: []byte(aqForeignVocabularyProcessYAML),
	})
	hostResolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("build host-side process resolver for %q: %v", aqForeignProcessName, err)
	}

	dispatchDeps := &internalmcp.DispatchDeps{
		Hydrator:  &aqHydrator{},
		Lifecycle: &asRedispatchLifecycle{status: status},
	}
	// Redispatch is refused unless a worker is draining the project's task
	// queue. This test is about the start-state guard, so the fixture supplies
	// the project root production always plumbs and a consumer that reports a
	// fresh pulse; the arm then checks that the liveness check really ran.
	liveness := &asLiveConsumer{}
	tool := internalmcp.NewDaemonToolWithDeps(aqTestRegistry(t), internalmcp.DaemonToolDeps{

		LocalEnqueuer:              enqueuer,
		DispatchDeps:               dispatchDeps,
		ProcessResolver:            hostResolver,
		PrerequisitePolicy:         aqAllowPrerequisite,
		EscalationProvider:         store,
		WorkflowStartStateResolver: pluginruntime.NewProtocolWorkflowStartStateResolver(router),
		ProjectRoot:                projectRoot,
		ConsumerLiveness:           liveness,
	})

	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{
		"action":  "redispatch",
		"task_id": taskID,
		"model":   "as-guard-model",
	}
	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("DaemonTool.Handle returned a transport-level error: %v", err)
	}
	if !result.IsError && liveness.askedFor != projectRoot {
		t.Fatalf("redispatch succeeded but the consumer-liveness check asked about %q, want the project root %q", liveness.askedFor, projectRoot)
	}
	return enqueuer, result
}

// asLiveConsumer reports a worker that pulsed just now for whatever project it
// is asked about, and records that project.
type asLiveConsumer struct{ askedFor string }

func (c *asLiveConsumer) LastConsumerPulse(_ context.Context, projectRoot string) (daemonproto.WorkerLivenessResult, error) {
	c.askedFor = projectRoot
	now := time.Now()
	return daemonproto.WorkerLivenessResult{ProjectRoot: projectRoot, LastSeen: &now, Found: true}, nil
}

func (c *asLiveConsumer) ProviderName() string { return "as-guard-live-consumer" }

// asAssertLeaseStartState asserts that the lease redispatch submitted starts at
// want — the plugin's own workflow_start_state answer — and names the deleted
// override when it does not.
func asAssertLeaseStartState(t *testing.T, result *gomcp.CallToolResult, enqueuer *aqRecordingEnqueuer, want string) {
	t.Helper()
	if result.IsError {
		t.Fatalf("redispatch was refused; want a lease starting at %q. Result: %s", want, aqResultText(t, result))
	}
	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected a workflow spec on the redispatched lease, got none")
	}
	if got := enqueuer.lastReq.Workflow.StartState; got != want {
		t.Fatalf("redispatch lease StartState %q, want %q (the plugin's workflow_start_state answer): something after the ask overrode the start state — the buildRedispatchWorkflowSpec override that ADR 0015 deleted has been reintroduced", got, want)
	}
}
