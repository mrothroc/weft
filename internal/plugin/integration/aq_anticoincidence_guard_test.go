package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	receiptadapter "wefthq.dev/weft/internal/testutil/receiptprovider/adapter"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
	internalmcp "wefthq.dev/weft/internal/mcp"
	internalplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
)

// TestAQAntiCoincidenceGuard_RealStdio_ForeignVocabulary is the permanent guard
// for the ADR 0014 namespace collision and its ADR 0015 repair.
//
// # The defect this guard exists to prevent
//
// The bundled software-engineering process names its states after SDLC task
// statuses: `todo`, `needs_design`, `in_progress`, `completed` and the rest are
// BOTH task statuses (owned by the storage plugin) AND process states (owned by
// the workflow file). That overlap is a coincidence of how one process was
// authored — process states are arbitrary, and a custom process may name them
// anything at all. The coincidence hid a namespace error for as long as it
// held: a dispatch change that started a workflow at the task's own status
// looked correct for every bundled workflow while breaking custom-workflow
// dispatch everywhere else. The change landed with a fully green unit suite;
// the failure surfaced only when seven end-to-end tests went red, because those
// fixtures resolved against vocabularies that disagree.
//
// docs/adr/0014-task-status-is-a-hint-at-enqueue.md records the collision and
// the first repair (task status as an enqueue-time HINT). docs/adr/0015-plugin-owns-status-to-state-mapping.md
// then removed the hint entirely: the host asks the active plugin where the
// workflow should start (the daemon `workflow_start_state` ask) and deletes its
// own status-to-state inference. There is no fallback. This test is the guard
// that keeps that deletion honest.
//
// # What it drives
//
// The REAL host ENQUEUE path (`DaemonTool.handleEnqueue` ->
// `applyPluginStartState`) against the REAL weft-local plugin binary over the
// REAL stdio transport, using a process whose state names were authored
// independently of every SDLC task status. The fixture vocabulary is disjoint
// from the SDLC status set on purpose: for it, "the task's status" and "a state
// in the definition" can never coincide, so a host that matches a status
// against `def.States` necessarily produces a DIFFERENT observable than the
// plugin's own answer — and in two of the four arms, necessarily produces no
// refusal at all where a refusal is required. That disjointness is what lets
// this guard catch a reintroduction of the deleted inference inside the shared
// chokepoint (`applyPluginStartState`), which BOTH enqueue and redispatch
// funnel through.
//
// The OTHER redispatch call site is out of this guard's reach and is owned by a
// sibling over the same real wire: an override reintroduced at the redispatch
// call site itself (`buildRedispatchWorkflowSpec`, after the plugin ask) never
// passes through the chokepoint, so only a redispatch-driven arm can see it.
// TestASRedispatchStartStateGuard_RealStdio_ForeignVocabulary in
// as_redispatch_guard_test.go (same package) drives that path and is the guard
// for it; read the two as a pair, this one owning the chokepoint and that one
// owning the redispatch call site.
//
// # What it deliberately does NOT cover
//
// The one case this guard cannot express is a name that is SIMULTANEOUSLY a
// task status AND a terminal state — in the bundled software-engineering
// definition that is `completed` (and `cancelled`). A name of that shape is
// invisible to a disjoint-vocabulary test, because there the two namespaces
// genuinely overlap. That arm is exercised over the same real wire by
// TestWorkflowStartStateRoundTrip_RealStdio_TerminalStatusRefused in
// workflow_start_state_roundtrip_test.go (same package): `completed` must be
// DECLINED (reason=no_reachable_entry), not mapped-and-flagged. Read the two
// tests as a pair — this one owns "the namespaces disagree", that one owns "the
// namespaces agree and the agreed name is terminal".
//
// This guard also cannot see the redispatch call site (`buildRedispatchWorkflowSpec`),
// because every arm here enters through enqueue; that path is owned by
// TestASRedispatchStartStateGuard_RealStdio_ForeignVocabulary (same package), as
// described under "What it drives" above.
func TestAQAntiCoincidenceGuard_RealStdio_ForeignVocabulary(t *testing.T) {
	homeDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "weft.db")

	// Phase 1: create a real project and a real task against the plugin while
	// the foreign vocabulary is NOT yet visible. Doing this with the foreign
	// file already in place would be fine for THIS process, but the fixture
	// step below must not race the plugin's per-process definition cache, and
	// the two phases keep each spawn's view of the world unambiguous.
	projectID, taskID := aqSeedRealTask(t, homeDir, dbPath)

	// Phase 2: author the foreign vocabulary as the project's tier-1 process.
	foreignRoot := t.TempDir()
	aqWriteForeignProcessFile(t, foreignRoot)

	// Phase 3: ONE live plugin process with the foreign definition visible —
	// and therefore with a process whose states cannot be confused with a task
	// status. All four arms run against this single process (the one spawned in
	// phase 1 was closed before this one started: two processes on one SQLite
	// file is the SQLITE_BUSY flake class).
	transport := spawnStagedWeftLocalAt(t, homeDir, dbPath, foreignRoot)
	router := aqRouterFor(t, transport)
	if projectID == "" || taskID == "" {
		t.Fatal("fixture seeding produced an empty project or task id")
	}

	// Arms A and B are the two halves of the plugin's rule 3 (see
	// plugins/weft-local/pluginserver/bridge_workflow_start_state.go). An OWNED
	// status that names no foreign state must fall back to the definition's
	// initial state; the SAME shape of name that the plugin does NOT own must be
	// refused as status_unowned. Only the status value differs between them, so
	// together they pin the ownership test that separates fallback from
	// refusal — a guard that only exercised A would accept a plugin that
	// silently accepts any foreign status string.
	t.Run("A owned status naming no foreign state starts at the definition initial", func(t *testing.T) {
		// `todo` is an SDLC task status the plugin owns; it names NO state in
		// the foreign vocabulary, so rule 3's fallback answers initial.
		enqueuer, result := aqEnqueueArm(t, router, foreignRoot, taskID, "todo")
		if result.IsError {
			t.Fatalf("a legitimate foreign-vocabulary dispatch was refused; enqueue returned: %s", aqResultText(t, result))
		}
		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected a workflow spec on the lease, got none")
		}
		if got := enqueuer.lastReq.Workflow.StartState; got != "intake" {
			t.Fatalf("StartState = %q, want %q (the foreign definition's initial state): an owned status that names no foreign state must fall back to the definition initial", got, "intake")
		}
	})

	t.Run("B a status that is neither owned nor a state refuses", func(t *testing.T) {
		// `not_a_status_and_not_a_state` is not in the SDLC status set and names
		// no foreign state. This is the ONLY arm that reaches the plugin's
		// status_unowned decline branch, which is why the STATUS is the variable
		// under test here.
		const status = "not_a_status_and_not_a_state"
		enqueuer, result := aqEnqueueArm(t, router, foreignRoot, taskID, status)
		if !result.IsError {
			got := ""
			if enqueuer.lastReq.Workflow != nil {
				got = enqueuer.lastReq.Workflow.StartState
			}
			t.Fatalf("enqueue succeeded with StartState=%q for task status %q: the host inferred a start state by matching the status against the process definition's states, then submitted a lease. That is the ADR 0014 namespace coincidence — task-status vocabulary is not process-state vocabulary — and ADR 0015 (docs/adr/0015-plugin-owns-status-to-state-mapping.md) deleted the inference. The plugin must supply the mapping, and a status it neither owns nor finds as a state must be refused.",
				got, status)
		}
		if enqueuer.lastReq.TaskID != "" {
			t.Fatalf("enqueue was refused but a lease was still submitted (task %q): a refusal must not dispatch", enqueuer.lastReq.TaskID)
		}
		aqAssertPluginDecline(t, result,
			`is not owned by this plugin and names no state in process "aq-foreign-vocabulary"`)
	})

	t.Run("C a status naming a terminal foreign state refuses", func(t *testing.T) {
		// `archived` IS a state in the foreign definition, but it is terminal,
		// so naming it is the definition of "no meaningful start state": the
		// plugin declines with no_reachable_entry. The deleted host inference
		// would have copied `archived` onto the lease instead.
		const status = "archived"
		enqueuer, result := aqEnqueueArm(t, router, foreignRoot, taskID, status)
		if !result.IsError {
			got := ""
			if enqueuer.lastReq.Workflow != nil {
				got = enqueuer.lastReq.Workflow.StartState
			}
			t.Fatalf("enqueue succeeded with StartState=%q for task status %q: the host inferred a start state by matching the status against the process definition's states and dispatched from a TERMINAL state. Task-status vocabulary is not process-state vocabulary — that is the ADR 0014 namespace coincidence — and ADR 0015 (docs/adr/0015-plugin-owns-status-to-state-mapping.md) deleted the inference. The plugin must supply the mapping, and a name that resolves only to a terminal state must be refused.",
				got, status)
		}
		if enqueuer.lastReq.TaskID != "" {
			t.Fatalf("enqueue was refused but a lease was still submitted (task %q): a refusal must not dispatch", enqueuer.lastReq.TaskID)
		}
		aqAssertPluginDecline(t, result,
			`state "archived" in process "aq-foreign-vocabulary" is not a usable entry: it is terminal`)
	})

	t.Run("D a status naming a non-terminal foreign state maps by definition lookup", func(t *testing.T) {
		// `enrichment` names a non-terminal state in the foreign definition, so
		// the plugin answers status_match with that state. This is the positive
		// control for arm C: the refusal there is about TERMINALITY, not about
		// the name failing to resolve.
		enqueuer, result := aqEnqueueArm(t, router, foreignRoot, taskID, "enrichment")
		if result.IsError {
			t.Fatalf("a status naming a non-terminal foreign state was refused; enqueue returned: %s", aqResultText(t, result))
		}
		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected a workflow spec on the lease, got none")
		}
		if got := enqueuer.lastReq.Workflow.StartState; got != "enrichment" {
			t.Fatalf("StartState = %q, want %q: the plugin must map a status that names a non-terminal state by looking the name up in the resolved definition", got, "enrichment")
		}
	})
}

// aqForeignProcessName is the process name the guard dispatches under. It is
// the name the host-side resolver is keyed by AND the name written into the
// foreign process file the plugin resolves.
const aqForeignProcessName = "aq-foreign-vocabulary"

// aqForeignVocabularyProcessYAML is the fixture vocabulary: the states this
// guard dispatches against.
//
// ⚠️ THE DISJOINTNESS IS LOAD-BEARING — DO NOT "TIDY" THESE NAMES. Every state
// below must stay disjoint from the SDLC task-status set (todo, claimed,
// needs_design, design_ready, ready_for_implementation, in_progress, verified,
// reviewing, waiting_for_human, escalated, blocked, completed, cancelled — the
// set in plugins/weft-local/internal/model/task_lifecycle_generated.go). The
// guard's whole discriminating power is that a task status can never coincide
// with one of these names, so a host that matches a status against def.States
// is forced to produce a different observable than the plugin's answer. Rename
// a state to something that happens to be a task status and the guard silently
// stops testing what it was written to test — the same way the original defect
// hid. If a future editor needs a name that IS a task status, that case belongs
// in TestWorkflowStartStateRoundTrip_RealStdio_TerminalStatusRefused, not here.
const aqForeignVocabularyProcessYAML = `process:
  name: aq-foreign-vocabulary
  version: "1.0"
  description: "state names authored independently of SDLC task-status vocabulary"
states:
  - name: intake
  - name: enrichment
  - name: broadcast
  - name: archived
    terminal: true
    terminal_kind: success
    terminal_order: 0
  - name: discarded
    terminal: true
    terminal_kind: failure
    terminal_order: 1
initial: intake
transitions:
  - from: intake
    to: [enrichment, discarded]
  - from: enrichment
    to: [broadcast, discarded]
  - from: broadcast
    to: [archived, discarded]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`

// aqWriteForeignProcessFile installs the fixture as the tier-1 project process
// file, which is the tier the plugin's own loader (coreprocess.LoadWithProvider)
// consults first — the same tier a real project override would use.
func aqWriteForeignProcessFile(t *testing.T, projectRoot string) {
	t.Helper()
	dir := filepath.Join(projectRoot, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	path := filepath.Join(dir, "process.yaml")
	if err := os.WriteFile(path, []byte(aqForeignVocabularyProcessYAML), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// spawnStagedWeftLocalAt starts the real staged weft-local binary over the real
// stdio transport with an explicit HOME, database path and project root, then
// completes the handshake and starts the read loop.
//
// It is modelled on spawnStagedWeftLocal (workflow_start_state_roundtrip_test.go)
// and deliberately separate rather than a modification of it: this guard needs
// to pin the database path and the project root ACROSS TWO spawns, and to vary
// whether the project root is set at all. When projectRoot is empty,
// WEFT_PROJECT_ROOT is not injected and the plugin runs with no on-disk process
// tier — which is what keeps phase 1 blind to the foreign vocabulary. The
// returned transport is closed via t.Cleanup.
func spawnStagedWeftLocalAt(t *testing.T, homeDir, dbPath, projectRoot string) *internalplugin.StdioTransport {
	t.Helper()

	transport := internalplugin.NewStdioTransport(stagedWeftLocalBinary(t))
	transport.SetEnv("HOME", homeDir)
	// WEFT_DB pins the store; without it the plugin would fall back to
	// WEFT_PROJECT_ROOT/.weft/sdlc.db and the second spawn would open a
	// DIFFERENT database from the first.
	transport.SetEnv("WEFT_DB", dbPath)
	transport.SetEnv("WEFT_NO_KEYCHAIN", "1")
	transport.SetEnv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(homeDir, ".weft-cache"))
	transport.SetEnv("WEFT_API_URL", "")
	transport.SetEnv("WEFT_API_TOKEN", "")
	transport.SetEnv("WEFT_AUTH_TOKEN", "")
	if projectRoot != "" {
		transport.SetEnv("WEFT_PROJECT_ROOT", projectRoot)
	}

	if err := transport.Start(); err != nil {
		t.Fatalf("transport.Start: %v", err)
	}
	t.Cleanup(func() { _ = transport.Close() })

	if _, err := internalplugin.Handshake(transport, nil); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	transport.StartReadLoop()
	return transport
}

// aqSeedRealTask creates a real project and a real task through the real plugin
// over the real wire, using a spawn with NO project root so the plugin never
// resolves (and caches) the foreign definition on this process.
//
// The transport is closed before returning: the caller spawns a second plugin
// on the same database file, and two processes writing one SQLite file is the
// SQLITE_BUSY flake class. Close() performs a graceful shutdown and returns
// after the child is reaped, so the file is no longer held when we return.
func aqSeedRealTask(t *testing.T, homeDir, dbPath string) (projectID, taskID string) {
	t.Helper()

	transport := spawnStagedWeftLocalAt(t, homeDir, dbPath, "")
	router := aqRouterFor(t, transport)

	projectID = routeStringField(t, router, "projects", "create",
		map[string]any{"name": "aq-foreign-vocabulary-project"}, "id")
	taskID = routeStringField(t, router, "daemon", daemon.MethodTaskCreate,
		map[string]any{"container_id": projectID, "title": "aq anti-coincidence guard task"}, "task_id")

	if err := transport.Close(); err != nil {
		t.Fatalf("closing the seeding plugin: %v", err)
	}
	return projectID, taskID
}

// aqRouterFor wires the real plugin manager + component router around an
// already-spawned transport, exactly as the production composition does. Both
// the daemon component (task reads, the workflow_start_state ask) and the
// projects component (fixture creation) are marked active.
func aqRouterFor(t *testing.T, transport *internalplugin.StdioTransport) *internalplugin.ComponentRouter {
	t.Helper()
	pm := internalplugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &internalplugin.ManagedPlugin{
		Discovered: internalplugin.DiscoveredPlugin{
			Manifest: &internalplugin.Manifest{Name: "weft-local"},
			Source:   internalplugin.SourceProject,
		},
		Transport:   transport,
		State:       internalplugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true, "projects": true},
	})
	return internalplugin.NewComponentRouter(pm)
}

// aqEnqueueArm drives one full host enqueue through DaemonTool.Handle with the
// given task status, and returns the recording enqueuer (which holds the
// observable StartState) plus the tool result.
//
// The status handed to the host is the status the host forwards to the plugin:
// the DispatchLifecycle stub's Get returns it, handleEnqueue reads it for the
// prerequisite check and then passes it to applyPluginStartState. The fake
// never consults the plugin itself, so a start state that reaches the lease can
// only have come from the plugin's answer.
func aqEnqueueArm(t *testing.T, router *internalplugin.ComponentRouter, foreignRoot, taskID, status string) (*aqRecordingEnqueuer, *gomcp.CallToolResult) {
	t.Helper()

	enqueuer := newAQRecordingEnqueuer()

	// The host-side process resolver is rooted at a BARE temp directory on
	// purpose. internal/process.ProcessResolver.Resolve HARD-ERRORS when a
	// process file exists in its project root whose name differs from the
	// requested one; the foreign file lives in foreignRoot (visible to the
	// PLUGIN through WEFT_PROJECT_ROOT), so the host root must not contain it.
	// This mirrors production: the plugin owns the on-disk tier.
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		aqForeignProcessName: []byte(aqForeignVocabularyProcessYAML),
	})
	hostResolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("build host-side process resolver for %q: %v", aqForeignProcessName, err)
	}

	dispatchDeps := &internalmcp.DispatchDeps{
		Hydrator:  &aqHydrator{},
		Lifecycle: &aqLifecycle{status: status},
	}
	tool := internalmcp.NewDaemonToolWithDeps(aqTestRegistry(t), internalmcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		LocalEnqueuer: enqueuer,
		DispatchDeps:  dispatchDeps,
		// ProcessResolver resolves the workflow NAMED by the enqueue argument.
		// It is not the plugin's resolver and must not be: the two ends
		// resolving differently is exactly what makes a host-side inference
		// visible.
		ProcessResolver:    hostResolver,
		PrerequisitePolicy: aqAllowPrerequisite,
		// The real resolver, over the real router, to the real plugin process.
		WorkflowStartStateResolver: pluginruntime.NewProtocolWorkflowStartStateResolver(router),
	})

	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{
		"action":   "enqueue",
		"task_id":  taskID,
		"workflow": aqForeignProcessName,
	}
	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("DaemonTool.Handle returned a transport-level error: %v", err)
	}
	return enqueuer, result
}

// aqAssertPluginDecline pins WHY a refused arm was refused. Asserting only
// result.IsError would accept a refusal produced by anything at all — a
// prerequisite check, a missing executor, a transport failure — and a guard
// that cannot tell its own subject's refusal from an unrelated one is green for
// the wrong reason. Both refusing arms must fail specifically because the
// PLUGIN declined the workflow_start_state ask, so this asserts the host's
// decline envelope (which also carries "refusing to infer a start state from
// task status") plus the arm's own distinguishing clause from the plugin's
// diagnostic.
func aqAssertPluginDecline(t *testing.T, result *gomcp.CallToolResult, armSpecific string) {
	t.Helper()
	text := aqResultText(t, result)
	for _, want := range []string{
		"workflow_start_state declined",
		"refusing to infer a start state from task status",
		armSpecific,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("refusal text does not contain %q, so this arm was NOT refused by the plugin's workflow_start_state decline; it was refused by something else and the guard would be green for the wrong reason. Full text: %s", want, text)
		}
	}
}

// aqResultText extracts the text of a tool result, tolerating an empty result
// rather than panicking: a nil/empty result is itself a failure worth reporting.
func aqResultText(t *testing.T, result *gomcp.CallToolResult) string {
	t.Helper()
	if result == nil || len(result.Content) == 0 {
		return "(no content)"
	}
	text, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		return "(non-text content)"
	}
	return text.Text
}

// aqRecordingEnqueuer is the minimal TaskEnqueuer stub the guard needs. It
// records the submitted request so the lease's StartState is observable.
//
// Unlike the mcp_test copy it carries no error: this guard never needs the
// submit itself to fail — every refusal it asserts is produced BEFORE SubmitTask
// by the start-state resolution.
type aqRecordingEnqueuer struct {
	*receiptadapter.Adapter
	lastReq internalmcp.EnqueueRequest
}

func (e *aqRecordingEnqueuer) SubmitTask(_ context.Context, req internalmcp.EnqueueRequest) error {
	e.lastReq = req
	return nil
}

// aqHydrator satisfies executor.Hydrator with a minimal quest. Task IDs and
// titles are not the subject of this guard.
type aqHydrator struct{}

func (h *aqHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	return &executor.Quest{
		Task: executor.TaskIdentity{ID: taskID, Title: "aq anti-coincidence guard task"},
	}, nil
}

// aqLifecycle is the neutral DispatchLifecycle stub. Get returns the ARM'S
// STATUS: that value is what handleEnqueue forwards to the plugin, so varying it
// per arm is what varies the question the plugin is asked.
type aqLifecycle struct {
	status string
}

func (l *aqLifecycle) Get(_ context.Context, taskID string) (*internalmcp.DispatchTask, error) {
	return &internalmcp.DispatchTask{ID: taskID, Status: l.status}, nil
}

func (l *aqLifecycle) ProjectProcessNameForTask(_ context.Context, _ string) (string, error) {
	return aqForeignProcessName, nil
}

func (l *aqLifecycle) ReopenForRedispatch(_ context.Context, _, _, _ string) error { return nil }

func (l *aqLifecycle) RestoreEscalated(_ context.Context, _, _ string) error { return nil }

func (l *aqLifecycle) EscalatedState() string { return "" }

// aqAllowPrerequisite admits every dispatch. Prerequisites are not the subject
// of this guard; the status still reaches applyPluginStartState because
// handleEnqueue reads it from the lifecycle before asking the policy.
func aqAllowPrerequisite(_ context.Context, _ internalmcp.DispatchTask, _ bool) (internalmcp.PrerequisiteResult, error) {
	return internalmcp.PrerequisiteResult{MayBegin: true}, nil
}

// aqTestRegistry mirrors the production registry shape (one adapter, one
// configured executor) even though the enqueue action never reaches it —
// `daemonActionRequiresRegistry("enqueue")` is false. It is built so the tool is
// assembled the way a real host assembles it rather than as a special case.
func aqTestRegistry(t *testing.T) *executor.ExecutorRegistry {
	t.Helper()
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("test", func(_ executor.ExecutorConfig) (executor.Executor, error) {
		return &aqNoopExecutor{}, nil
	})
	if err := reg.LoadFromConfig([]executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}
	return reg
}

// aqNoopExecutor satisfies executor.Executor with an immediately-closed event
// channel; it is never executed by this guard.
type aqNoopExecutor struct{}

func (e *aqNoopExecutor) Execute(_ context.Context, _ string, _ *executor.Quest) (<-chan executor.Event, error) {
	ch := make(chan executor.Event)
	close(ch)
	return ch, nil
}

func (*aqRecordingEnqueuer) ValidateRunContract(context.Context) error { return nil }

func newAQRecordingEnqueuer() *aqRecordingEnqueuer {
	q := &aqRecordingEnqueuer{}
	q.Adapter = receiptadapter.NewAdapter(q.SubmitTask, nil, nil)
	return q
}
