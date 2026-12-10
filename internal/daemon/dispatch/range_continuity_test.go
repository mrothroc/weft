//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
	hostprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/nativecapture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const chainedRangeWorkflow = `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: compose, execution: {model: model-a, options: {effort: high}, session_affinity: alpha}}
 - {name: checkpoint}
 - {name: beta, executor_action: apply, execution: {model: model-b, options: {effort: medium}, session_affinity: alpha}}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [checkpoint]}
 - {from: checkpoint, to: [beta]}
 - {from: beta, to: [omega]}
`

type chainFixture struct {
	root, capture, binary, claimant string
	policy                          rangeTaskPolicy
	refuseResume                    bool
}

func newChainFixture(t *testing.T) *chainFixture {
	t.Helper()
	deps, _, policy := rangedFixture(t, chainedRangeWorkflow, &fullRangeBaselineGates{})
	_ = deps
	f := &chainFixture{root: policy.root, policy: *policy}
	f.binary, f.capture = nativecapture.NewNativeCapture(t, `i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done
if [ "${RANGE_RESUME_FAILURE:-}" = yes ] && [ "$2" = resume ]; then printf 'recorded session unavailable\n' >&2; exit 7; fi
printf 'stage %s\n' "$n" >> result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture
printf '%s\n' '{"type":"thread.started","thread_id":"persisted-author-session"}' '{"type":"item.completed","item":{"type":"agent_message","text":"persisted author output"}}' '{"type":"turn.completed"}'
`)

	return f
}
func (f *chainFixture) service(t *testing.T) *dispatch.Service {
	t.Helper()
	policy := f.policy
	registry := iexecutor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{Surface: builtins.SurfaceWorker, Verbosity: executor.VerbosityQuiet, LookPath: func(string) (string, error) { return f.binary, nil }})
	if f.refuseResume {
		registry.RegisterAdapter("codex", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
			if cfg.Invocation != nil && cfg.Invocation.Session != nil && cfg.Invocation.Session.Resume != nil {
				return nil, &iexecutor.SessionResumeError{Adapter: "codex", Reason: "retained session unavailable sentinel"}
			}
			return codex.NewWorkerAdapterFactory(executor.VerbosityQuiet, func(string) (string, error) { return f.binary, nil })(cfg)
		})
	}
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "base-model", MaxConcurrent: 1, EnvAllowlist: []string{"PATH", "TMPDIR", "RANGE_RESUME_FAILURE"}}}); err != nil {
		t.Fatal(err)
	}
	resolver, err := hostprocess.NewProcessResolver(t.Context(), f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskRangePosition {
			answer, err := policy.call(ctx, method, raw)
			if err != nil {
				return nil, err
			}
			var position daemonproto.TaskRangePosition
			if err = json.Unmarshal(answer, &position); err != nil {
				return nil, err
			}
			position.Claimant = f.claimant
			return json.Marshal(position)
		}
		if method == daemonproto.MethodTaskAdhocReserve {
			p, err := daemonproto.DecodeAdhocEffectRequest(daemonproto.MethodTaskAdhocReserve, raw)
			if err != nil {
				return nil, err
			}
			if f.claimant != "" && p.Operation.ActorID != f.claimant {
				return nil, errors.New("provider refused a different author")
			}
			f.claimant = p.Operation.ActorID
		}
		answer, err := policy.call(ctx, method, raw)
		f.policy = policy
		return answer, err
	}
	caps := runcomposition.Capabilities{Gates: &fullRangeBaselineGates{}, Prompts: worker.DefaultPromptContextExtractor()}
	return dispatch.NewService(dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolver, Registry: registry, BootConfig: dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Model: "base-model"}}}, Hydration: &dispatch.DispatchDeps{Lifecycle: &policy, Hydrator: iexecutor.NewMapHydrator()}, WorkflowStartStateResolver: &policy, PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}, Adhoc: &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), ExecutionSettingsVersion: executor.ExecutionSettingsVersion, Capabilities: caps, TaskOwner: "fixture-owner", TaskCall: call, ReferenceBootstrap: func(ctx context.Context, authority *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return authority.ReferenceBootstrap(ctx, "fixture-owner")
	}, EngineFactory: runcomposition.EngineFactoryFromRegistry(registry)}})
}
func (f *chainFixture) input(entry, end string) dispatch.DispatchInput {
	return dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "native", Workflow: "opaque-baseline"}, StageRange: &worker.WorkflowRange{Entry: entry, End: end}}
}
func (f *chainFixture) record(t *testing.T, id string) executor.RunState {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err = db.QueryRow(`SELECT state_json FROM run_states WHERE run_id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var state executor.RunState
	if err = json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	return state
}
func TestAdhocChainedRangesResumePersistedAffinity(t *testing.T) {
	f := newChainFixture(t)
	first, err := f.service(t).Dispatch(t.Context(), f.input("alpha", "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	source := f.record(t, first.RunID)
	persisted := source.AffinitySessions["alpha"].SessionID
	if persisted != "persisted-author-session" {
		t.Fatalf("source did not persist affinity: %q", persisted)
	}
	// The source checkout moves after range one; the successor must use the
	// retained result head, never the checkout's newer HEAD or the old worktree.
	if err = os.WriteFile(filepath.Join(f.root, "later.txt"), []byte("later checkout"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.root, "add", "later.txt")
	fixtureGit(t, f.root, "commit", "-qm", "later source checkout")
	checkout := fixtureGit(t, f.root, "rev-parse", "HEAD")
	second, err := f.service(t).Dispatch(t.Context(), f.input("checkpoint", "omega"))
	if err != nil {
		t.Fatal(err)
	}
	if outcome, code := dispatch.ClassifyOutcome(second, err); outcome != "range_completed" || code != 0 {
		t.Fatal(outcome, code)
	}
	imports := 0
	for _, receipt := range second.Observation.Events {
		event := receipt.Event
		if event == nil {
			continue
		}
		if event.Kind == "run_state_mutation" {
			var payload struct{ Import *executor.ImportRequest }
			if err = json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Import != nil {
				imports++
				if event.Durability != "required" || payload.Import.SourceRunID != first.RunID || payload.Import.TargetRunID != second.RunID {
					t.Fatal("uncertified import event", event)
				}
			}
		}
		if (event.Kind == "state_ack" || event.Kind == "progress") && imports != 1 {
			t.Fatal("workflow effects preceded required import acknowledgment")
		}
	}
	if imports != 1 {
		t.Fatalf("required import event count=%d", imports)
	}
	target := f.record(t, second.RunID)
	if target.ImportedFrom != first.RunID || target.ImportedRevision != source.Revision || target.Context.AuthorRef != source.Context.AuthorRef || target.Context.ExecutionID == source.Context.ExecutionID {
		t.Fatalf("successor binding/provenance=%+v", target)
	}
	if second.Result.BaseCommit != first.Result.HeadCommit || fixtureGit(t, f.root, "rev-parse", "HEAD") != checkout {
		t.Fatalf("successor started from checkout instead of result: %+v", second.Result)
	}
	freshGrantSnapshot := gitfixture.ReadManagedSnapshot(t, f.root, filepath.Join(f.capture, "1.git"))
	freshGrantRoots, freshGrantErr := json.Marshal(freshGrantSnapshot.LeaseWriteDirectories())
	if freshGrantErr != nil {
		t.Fatal(freshGrantErr)
	}
	freshGrant := "sandbox_workspace_write.writable_roots=" + string(freshGrantRoots)
	freshArgv := nativecapture.NativeArgs(t, f.capture, 1)
	freshWant := []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a", "-c", `model_reasoning_effort="high"`, "-c", freshGrant, "--json", "-"}
	if !reflect.DeepEqual(freshArgv, withCodexDocsMCPOverride(t, freshWant)) {
		t.Fatalf("fresh argv=%q want=%q", freshArgv, freshWant)
	}
	argv := nativecapture.NativeArgs(t, f.capture, 2)
	grantSnapshot := gitfixture.ReadManagedSnapshot(t, f.root, filepath.Join(f.capture, "2.git"))
	grantRoots, grantErr := json.Marshal(grantSnapshot.LeaseWriteDirectories())
	if grantErr != nil {
		t.Fatal(grantErr)
	}
	grant := "sandbox_workspace_write.writable_roots=" + string(grantRoots)
	want := []string{"exec", "resume", persisted, "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-b", "-c", `model_reasoning_effort="medium"`, "-c", grant, "--json", "-"}
	if !reflect.DeepEqual(argv, withCodexDocsMCPOverride(t, want)) {
		t.Fatalf("resumed argv=%q want=%q", argv, want)
	}
	a, err := os.ReadFile(filepath.Join(f.capture, "1.cwd"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(f.capture, "2.cwd"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) == string(b) {
		t.Fatal("separate dispatch reused a disposed worktree")
	}
	if fixtureGit(t, f.root, "show", second.Result.RefName+":result.txt") != "stage 1\nstage 2" {
		t.Fatal("predecessor workspace content lost")
	}
	if got := f.record(t, first.RunID).ReservedFor; got != second.RunID {
		t.Fatal("source was not consumed under task exclusivity", got)
	}
	raw, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "imported_outputs") {
		t.Fatal("source outputs were not imported")
	}
}
func TestAdhocRangeMissingAffinityRefusedBeforeLease(t *testing.T) {
	f := newChainFixture(t)
	f.policy.current = "checkpoint"
	out, err := f.service(t).Dispatch(t.Context(), f.input("checkpoint", "omega"))
	if err == nil || !strings.Contains(err.Error(), "SESSION_AFFINITY_MISSING") || out.Observation != nil {
		t.Fatalf("missing continuity admitted: %+v err=%v", out, err)
	}
	if _, err = os.Stat(filepath.Join(f.capture, "count")); !os.IsNotExist(err) {
		t.Fatal("missing context launched engine", err)
	}
}
func TestAdhocChainedRangeUnavailableSessionEscalates(t *testing.T) {
	f := newChainFixture(t)
	if _, err := f.service(t).Dispatch(t.Context(), f.input("alpha", "checkpoint")); err != nil {
		t.Fatal(err)
	}
	f.refuseResume = true
	out, err := f.service(t).Dispatch(t.Context(), f.input("checkpoint", "omega"))
	if got, _ := dispatch.ClassifyOutcome(out, err); got != "escalated" {
		t.Fatalf("resume failure outcome=%s err=%v", got, err)
	}
	var reason string
	for _, receipt := range out.Observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			var p executor.TerminalPayload
			if e := json.Unmarshal(receipt.Event.Payload, &p); e != nil {
				t.Fatal(e)
			}
			reason = p.Event.Reason
		}
	}
	if reason != "SESSION_RESUME_UNAVAILABLE" {
		t.Fatalf("resume failure=%s", reason)
	}
	state := f.record(t, out.RunID)
	if state.ImportedFrom == "" {
		t.Fatal("failed successor did not consume its source")
	}
	visit := state.StageVisits[len(state.StageVisits)-1]
	if visit.Termination == nil || !strings.Contains(visit.Termination.Message, "retained session unavailable sentinel") {
		t.Fatal("resume explanation lost", visit.Termination)
	}
	db, e := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if e = db.QueryRow("SELECT payload FROM adhoc_operations WHERE run_id=? AND kind='escalate'", out.RunID).Scan(&raw); e != nil {
		t.Fatal(e)
	}
	var operation struct {
		Value struct {
			Command json.RawMessage `json:"command"`
		} `json:"value"`
	}
	if e = json.Unmarshal(raw, &operation); e != nil {
		t.Fatal(e)
	}
	command, e := daemonproto.DecodeTaskAdhocCommand(operation.Value.Command)
	if e != nil {
		t.Fatal(e)
	}
	if command.Event == nil || command.Event.Reason != "SESSION_RESUME_UNAVAILABLE" || command.Message != command.Event.Reason || command.Event.Diagnostic == nil || !strings.Contains(command.Event.Diagnostic.Message, "retained session unavailable sentinel") {
		t.Fatal("journaled escalation lost original explanation", command)
	}
}

func TestAdhocRangeFrozenPredecessorRecheckedUnderTaskGuard(t *testing.T) {
	f := newChainFixture(t)
	first, err := f.service(t).Dispatch(t.Context(), f.input("alpha", "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := f.service(t).PrepareDispatch(t.Context(), f.input("checkpoint", "omega"), dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(`UPDATE run_states SET handoff_json=json_set(handoff_json, '$.Phase', 'sealed') WHERE run_id=?`, first.RunID); err != nil {
		t.Fatal(err)
	}
	out, err := prepared.Submit(t.Context())
	if !errors.Is(err, executor.ErrContinuityBindingMismatch) || out.Observation != nil {
		t.Fatalf("changed predecessor reached runner: %+v %v", out, err)
	}
	count, err := os.ReadFile(filepath.Join(f.capture, "count"))
	if err != nil || string(count) != "1" {
		t.Fatal("changed predecessor launched another engine", string(count), err)
	}
	if f.record(t, first.RunID).ReservedFor != "" {
		t.Fatal("changed predecessor was consumed")
	}
}

func TestAdhocRangeReleasesLeaseForImmediateSuccessor(t *testing.T) {
	f := newChainFixture(t)
	first, err := f.service(t).Dispatch(t.Context(), f.input("alpha", "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	assertReleased := func(id string) {
		t.Helper()
		db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		var state, phase string
		var releases, unresolved, attempt int
		if err = db.QueryRow(`SELECT g.state,b.phase,g.attempt,(SELECT count(*) FROM adhoc_operations o WHERE o.lease_token=g.lease_token AND o.kind='release' AND o.state='confirmed') FROM adhoc_grants g JOIN adhoc_task_bindings b ON b.lease_token=g.lease_token WHERE g.run_id=?`, id).Scan(&state, &phase, &attempt, &releases); err != nil {
			t.Fatal(err)
		}
		if !adhoclease.GrantReleased(state) || phase != "closed" || releases != 1 || attempt != 1 {
			t.Fatalf("range retained lease authority: state=%s binding=%s release_receipts=%d", state, phase, releases)
		}
		if err = db.QueryRow(`SELECT count(*) FROM adhoc_task_bindings WHERE task_ref='item' AND phase<>'closed'`).Scan(&unresolved); err != nil || unresolved != 0 {
			t.Fatal("unresolved task attachment", unresolved, err)
		}
	}
	assertReleased(first.RunID)
	if got, _ := dispatch.ClassifyOutcome(first, nil); got != "range_completed" {
		t.Fatal(got)
	}
	second, err := f.service(t).Dispatch(t.Context(), f.input("checkpoint", "omega"))
	if err != nil {
		t.Fatal("immediate successor refused after completed range", err)
	}
	assertReleased(second.RunID)
	if second.RunID == first.RunID || second.AdmissionKey == first.AdmissionKey {
		t.Fatal("successor reused admission")
	}
	if got, _ := dispatch.ClassifyOutcome(second, nil); got != "range_completed" {
		t.Fatal(got)
	}
}

func TestAdhocChainedRangeEngineFailureIsNotResumeRefusal(t *testing.T) {
	f := newChainFixture(t)
	first, err := f.service(t).Dispatch(t.Context(), f.input("alpha", "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RANGE_RESUME_FAILURE", "yes")
	out, err := f.service(t).Dispatch(t.Context(), f.input("checkpoint", "omega"))
	if got, _ := dispatch.ClassifyOutcome(out, err); got != "failed" {
		t.Fatalf("untyped engine exit outcome=%s err=%v", got, err)
	}
	state := f.record(t, out.RunID)
	visit := state.StageVisits[len(state.StageVisits)-1]
	if visit.Termination == nil || strings.Contains(visit.Termination.Reason, "SESSION_RESUME_UNAVAILABLE") || !strings.Contains(visit.Termination.Reason, "recorded session unavailable") {
		t.Fatal("ordinary failure misclassified or lost", visit.Termination)
	}
	if out.Result != nil {
		t.Fatalf("failed range returned a result for its removed branch: %+v", out.Result)
	}
	if out.Observation == nil {
		t.Fatal("failed range has no terminal observation")
	}
	var terminal struct {
		Result *dispatch.ResultReference `json:"result_reference"`
	}
	for _, receipt := range out.Observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			if err := json.Unmarshal(receipt.Event.Payload, &terminal); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if terminal.Result == nil || !strings.HasPrefix(terminal.Result.RefName, "refs/heads/weft/lease/") {
		t.Fatalf("failed range terminal observation has no lease ref: %+v", terminal.Result)
	}
	branch := out.LeaseBranchDisposition
	if branch == nil || branch.State != executor.LeaseBranchRemoved || branch.Ref != terminal.Result.RefName {
		t.Fatalf("failed range did not report removal of %s: %+v", terminal.Result.RefName, branch)
	}
	if got := fixtureGit(t, f.root, "for-each-ref", "--format=%(refname)", branch.Ref); got != "" {
		t.Fatalf("failed range lease ref still exists: %s", got)
	}
	if first.Result == nil {
		t.Fatal("completed predecessor has no result")
	}
	if got := fixtureGit(t, f.root, "rev-parse", "--verify", first.Result.RefName); got != first.Result.HeadCommit {
		t.Fatalf("predecessor baseline moved: got %s, want %s", got, first.Result.HeadCommit)
	}
}

// withCodexDocsMCPOverride resolves the running engine binary and returns the
// managed expected argv with the shared docs-only MCP override merged in.
func withCodexDocsMCPOverride(t *testing.T, want []string) []string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	return executortest.CodexDocsOnlyMCPOverride(t, binary, want)
}
