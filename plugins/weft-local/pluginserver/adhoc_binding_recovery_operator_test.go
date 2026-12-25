//go:build darwin || linux

package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/shlex"
	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/worker/runtimepath"
	localprovider "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/workflow"
	sdlc "wefthq.dev/weft/sdlc-contract"
)

type bindingOwnerResult struct {
	Grant   adhoclease.Grant
	Binding adhoclease.TaskBinding
}

func TestBindingRecoveryOwnerChild(t *testing.T) {
	root := os.Getenv("FIXTURE_BINDING_OWNER_ROOT")
	if root == "" {
		return
	}
	inputs := runtimepath.Capture()
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	cfg, err := journal.ExistingAdhocConfig(t.Context(), layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	s, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	result, err := acquireFixtureBinding(t.Context(), journal, s, root, os.Getenv("FIXTURE_BINDING_OWNER_TASK"), os.Getenv("FIXTURE_BINDING_OWNER_PROVIDER"), os.Getenv("FIXTURE_BINDING_OWNER_STORE"), "recovering-actor")
	if err = errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(os.Stdout).Encode(result); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func acquireFixtureBinding(ctx context.Context, j *admissionstore.Store, s *adhoclease.Store, root, task, owner, store, actor string) (out bindingOwnerResult, err error) {
	key := uuid.NewString()
	frozen, err := json.Marshal(struct {
		Input    dispatch.DispatchInput
		Workflow executor.WorkflowSpec
	}{
		Input:    dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Root: root, TaskID: task, Executor: "codex", Model: "fixture", Workflow: "software-engineering"}},
		Workflow: executor.WorkflowSpec{ProcessName: "software-engineering", ProcessYAML: string(sdlc.MustRead("software-engineering"))},
	})
	if err != nil {
		return out, err
	}
	record, _, err := j.Resolve(ctx, admissionstore.Candidate{Scope: "fixture", Kind: "enqueue", Key: key, Digest: "fixture", Placement: "adhoc", FrozenRequest: frozen}, uuid.NewString)
	if err != nil {
		return out, err
	}
	run, err := j.Stamp(ctx, record, time.Now().UTC())
	if err != nil {
		return out, err
	}
	out.Grant, err = s.Acquire(ctx, adhoclease.GrantRequest{Admission: run, SourceRoot: root, TaskRef: task, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		return out, err
	}
	out.Binding, err = s.RequestTaskBinding(ctx, out.Grant, owner, store, actor)
	return out, err
}

func moveBindingToExitedOwner(t *testing.T, f *coordFixture) {
	t.Helper()
	ctx := t.Context()
	g, b := f.adapter.Grant, f.adapter.Binding
	p := f.request(t, "reserve")
	if err := f.host.RecordIntent(ctx, g, taskcoord.Operation(p), adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	if err := f.host.AbandonUnadmitted(ctx, g, b, taskcoord.Operation(p)); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, self, "-test.run=^TestBindingRecoveryOwnerChild$")
	child.Env = append(f.environ(t), "FIXTURE_BINDING_OWNER_ROOT="+f.root, "FIXTURE_BINDING_OWNER_TASK="+f.task,
		"FIXTURE_BINDING_OWNER_PROVIDER="+b.PluginOwner, "FIXTURE_BINDING_OWNER_STORE="+b.StoreID)
	raw, err := child.Output()
	if err != nil {
		t.Fatalf("create binding in distinct native owner: %v", err)
	}
	var result bindingOwnerResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal("decode fixture grant", err)
	}
	f.adapter.Grant, f.adapter.Binding = result.Grant, result.Binding
}

func TestAdhocBindingRecoveryAfterFailedCancel(t *testing.T) {
	for _, override := range []bool{false, true} {
		name := "receipt_missing"
		if override {
			name = "audited_override"
		}
		t.Run(name, func(t *testing.T) {
			exerciseRetainedBinding(t, override)
		})
	}
}

// strandRetainedBinding leaves a binding whose owner has exited and whose cancel
// failed, so the provider guard is retained, as a recovery_required run leaves it.
func strandRetainedBinding(t *testing.T, f *coordFixture) taskcoord.Call {
	t.Helper()
	moveBindingToExitedOwner(t, f)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	originalCall := f.adapter.Call
	p := f.issue(t, f.request(t, "progress"))
	f.adapter.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskAdhocCancel {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_expired")
		}
		return originalCall(ctx, method, raw)
	}
	if err := f.adapter.Cancel(t.Context(), p); err == nil {
		t.Fatal("fixture cancel unexpectedly settled")
	}
	f.adapter.Call = originalCall
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("failed cancel did not retain the guard")
	}
	return originalCall
}

func exerciseRetainedBinding(t *testing.T, override bool) {
	f := newCoordFixture(t)
	originalCall := strandRetainedBinding(t, f)
	ctx := t.Context()
	journal := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
	competing, err := acquireFixtureBinding(ctx, journal, f.host, f.root, f.task, f.adapter.Binding.PluginOwner, f.adapter.Binding.StoreID, "different-actor")
	if err == nil {
		t.Fatal("binding failed to exclude another acquisition of its task")
	}
	if err := f.host.Fence(ctx, competing.Grant); err != nil {
		t.Fatal(err)
	}
	if !override && f.host.RotateReferenceIssuer(ctx) == nil {
		t.Fatal("retained binding allowed rotation")
	}
	t.Log("failed cancel retained the provider guard and blocked another binding")
	layout, err := f.runtimeInputs(t).Layout()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := journal.ExistingAdhocConfig(ctx, layout, f.runtimeInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := adhoclease.OpenEffectAttachment(ctx, cfg.Path, layout, cfg.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = attachment.Close() }()
	read := func() adhoclease.BindingRecoveryEntry {
		t.Helper()
		reader, err := adhoclease.OpenExistingIssuer(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		value, err := reader.RetainedBindings(ctx, f.root)
		if err = errors.Join(err, reader.Close()); err != nil || len(value) != 1 {
			t.Fatalf("expected one retained binding, got %d: %v", len(value), err)
		}
		return value[0]
	}
	before := f.count(t, "adhoc_effect_consumptions")
	businessReceipts := originalBindingReceipts(t, f)
	taskBefore, err := f.store.GetTask(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	row := read()
	req := adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: f.root, ExpectedRecord: row.Digest, Reason: "settle interrupted dispatch"}
	handle, _, err := attachment.BeginBindingRecovery(ctx, req)
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		if !errors.Is(err, adhoclease.ErrBindingOwnerUnproven) || f.count(t, "adhoc_effect_consumptions") != before {
			t.Fatalf("unattested native host was not held: %v", err)
		}
		t.Log("platform cannot attest the native owner, so recovery refused without changing consumption")
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	lostRelease, cancelUnavailable := false, override
	call := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if cancelUnavailable && method == daemonproto.MethodTaskAdhocCancel {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
		}
		if override && method == daemonproto.MethodTaskAdhocInspect {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
		}
		resp, err := originalCall(ctx, method, raw)
		if !override && method == daemonproto.MethodTaskAdhocRelease && err == nil && !lostRelease {
			lostRelease = true
			return nil, errors.New("fixture lost the response after durable guard release")
		}
		return resp, err
	}
	open := func(context.Context, *adhoclease.BindingRecovery) (taskcoord.Call, func() error, error) {
		return call, func() error { return nil }, nil
	}
	if override {
		if _, err := taskcoord.SettleBinding(ctx, handle, open); !errors.Is(err, adhoclease.ErrBindingRemoteUnproven) {
			t.Fatalf("unavailable inspection without the override was not refused: %v", err)
		}
		if f.count(t, "adhoc_effect_consumptions") != before {
			t.Fatal("failed inspection changed consumption")
		}
		req.ExpectedRecord = read().Digest
		req.AllowUnknown = "provider confirmed unavailable historical lookup"
		handle, _, err = attachment.BeginBindingRecovery(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := taskcoord.SettleBinding(ctx, handle, open); !errors.Is(err, adhoclease.ErrBindingRemoteUnproven) ||
			f.count(t, "adhoc_effect_consumptions") != before || f.count(t, "adhoc_task_guards") != 1 {
			t.Fatalf("override failed to retain the binding without a winning receipt: %v", err)
		}
		cancelUnavailable = false
	}
	if !override {
		if _, err := taskcoord.SettleBinding(ctx, handle, open); !errors.Is(err, adhoclease.ErrBindingRemoteUnproven) ||
			!lostRelease || f.count(t, "adhoc_task_guards") != 0 {
			t.Fatalf("lost release response was not retained as uncertain: %v", err)
		}
		handle, _, err = attachment.BeginBindingRecovery(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
	}
	var result adhoclease.BindingRecoveryResult
	if override {
		result, err = taskcoord.SettleBinding(ctx, handle, open)
	} else {
		result, err = raceBindingReadback(ctx, handle, open, originalCall)
	}
	if err != nil || !result.GuardAbsent || result.State != "confirmed" {
		t.Fatalf("binding recovery state=%s: %v", result.State, err)
	}
	taskAfter, err := f.store.GetTask(ctx, f.task)
	if err != nil || taskBefore.ClaimedBy != taskAfter.ClaimedBy || taskBefore.Status != taskAfter.Status || taskAfter.LockedBy != "" {
		t.Fatal("recovery changed claimant or lifecycle or retained the task lock", err)
	}
	var tombstones, releases int
	if err := f.store.DB().QueryRow(`SELECT SUM(outcome='cancelled'),SUM(effect_kind='release' AND outcome='receipt') FROM adhoc_effect_consumptions`).Scan(&tombstones, &releases); err != nil || tombstones != 1 || releases != 1 {
		t.Fatalf("expected one cancel tombstone and one release receipt, got %d and %d: %v", tombstones, releases, err)
	}
	if f.count(t, "adhoc_effect_consumptions") != before+2 || !slices.Equal(originalBindingReceipts(t, f), businessReceipts) {
		t.Fatal("recovery changed original operation consumption")
	}
	if audit := result.Receipt.OperationID; audit != attachment.BindingRecoveryOperationID(row.ID) || !strings.Contains(result.NextPolicy, "weft tasks release --task-id") {
		t.Fatal("recovery audit/claimant guidance missing")
	}
	hostDB, err := sql.Open("sqlite", cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hostDB.Close() }()
	var actualReason, actualActor string
	if err := hostDB.QueryRow(`SELECT json_extract(CAST(payload AS TEXT),'$.value.reason'),json_extract(CAST(payload AS TEXT),'$.value.actor')
FROM adhoc_operations WHERE operation_id=? AND kind='reconcile' AND state='confirmed'`, result.Receipt.OperationID).Scan(&actualReason, &actualActor); err != nil ||
		actualReason != req.Reason || actualActor != "uid:"+strconv.Itoa(os.Geteuid()) {
		t.Fatalf("confirmed audit missing operator and reason: %v", err)
	}
	if override {
		var justification string
		if err := hostDB.QueryRow(`SELECT json_extract(CAST(payload AS TEXT),'$.value.justification')
FROM adhoc_operations WHERE kind='reconcile' AND state='confirmed'
AND json_extract(CAST(payload AS TEXT),'$.value.parent_operation_id')=?`, result.Receipt.OperationID).Scan(&justification); err != nil || justification != req.AllowUnknown {
			t.Fatalf("missing confirmed override authorization: %v", err)
		}
	}
	if !override {
		if err := f.host.RotateReferenceIssuer(ctx); err != nil {
			t.Fatalf("settled binding still pins its original epoch: %v", err)
		}
		t.Log("issuer rotated once its binding debt was settled")
	}
	_, replay, err := attachment.BeginBindingRecovery(ctx, req)
	if err != nil || replay == nil || !replay.Replayed || replay.Receipt != result.Receipt || f.count(t, "adhoc_effect_consumptions") != before+2 || !slices.Equal(originalBindingReceipts(t, f), businessReceipts) {
		t.Fatalf("exact retry did not read back the only audit: %v", err)
	}
	if _, err := newRootTaskService(f.store, f.root).Release(ctx, f.task, taskAfter.ClaimedBy, "release claim after binding recovery"); err != nil {
		t.Fatal(err)
	}
	if override {
		dispatchRecoveredFixtureTask(t, f)
	}
	t.Log("settlement recorded one audit and one release and preserved claim policy")
}

func originalBindingReceipts(t *testing.T, f *coordFixture) []string {
	t.Helper()
	rows, err := f.store.DB().Query(`SELECT receipt FROM adhoc_effect_consumptions
WHERE outcome='receipt' AND effect_kind<>'release' ORDER BY reference_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var result []string
	for rows.Next() {
		var receipt string
		if err := rows.Scan(&receipt); err != nil {
			t.Fatal(err)
		}
		result = append(result, receipt)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func raceBindingReadback(ctx context.Context, recovery *adhoclease.BindingRecovery, open func(context.Context, *adhoclease.BindingRecovery) (taskcoord.Call, func() error, error), call taskcoord.Call) (adhoclease.BindingRecoveryResult, error) {
	pending, err := recovery.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].Operation.Kind != "release" {
		return adhoclease.BindingRecoveryResult{}, errors.Join(errors.New("expected the uncertain release"), err)
	}
	control, err := recovery.CancelControl(ctx, pending[0])
	if err != nil {
		return adhoclease.BindingRecoveryResult{}, err
	}
	raw, err := json.Marshal(control)
	if err != nil {
		return adhoclease.BindingRecoveryResult{}, err
	}
	var results [2]adhoclease.BindingRecoveryResult
	var failures [3]error
	var group sync.WaitGroup
	group.Go(func() {
		reply, err := call(ctx, daemonproto.MethodTaskAdhocCancel, raw)
		if err == nil {
			err = recovery.AcknowledgeCancellation(ctx, pending[0], control, reply)
		}
		failures[2] = err
	})
	for i := range results {
		group.Go(func() { results[i], failures[i] = taskcoord.SettleBinding(ctx, recovery, open) })
	}
	group.Wait()
	if err := errors.Join(failures[:]...); err != nil {
		return results[0], err
	}
	if results[0].Receipt != results[1].Receipt || results[0].Replayed == results[1].Replayed {
		return results[0], errors.New("concurrent recovery failed to converge on a single settlement receipt")
	}
	return results[0], nil
}

func dispatchRecoveredFixtureTask(t *testing.T, f *coordFixture) {
	t.Helper()
	git := func(args ...string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), "git", append([]string{"-C", f.root}, args...)...)
		command.Env = f.environ(t)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("prepare fixture checkout: %v\n%s", err, output)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(f.root, ".gitignore"), []byte(".weft/*.db*\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "delivery.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(taskBackedSingleStageWorkflow), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	p, err := localprovider.New("", localprovider.WithStore(f.store), localprovider.WithProjectRoot(f.root), localprovider.WithRuntimeInputs(f.runtimeInputs(t)))
	if err != nil {
		t.Fatal(err)
	}
	backend, err := newDaemonDispatchMCPBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	resolve, err := process.NewProcessResolver(t.Context(), f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	reads := adhocReadPorts{backend}
	engine := &adhocPolicyEngine{environment: f.environ(t)}
	deps := dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolve, WorkflowStartStateResolver: reads,
		Hydration: &dispatch.DispatchDeps{Lifecycle: reads, Hydrator: reads},
		PrerequisitePolicy: func(ctx context.Context, task dispatch.DispatchTask, force bool) (dispatch.PrerequisiteResult, error) {
			row, err := f.store.GetTask(ctx, task.ID)
			if err != nil {
				return dispatch.PrerequisiteResult{}, err
			}
			res, err := backend.prerequisites.CheckPrerequisites(ctx, row, force)
			return dispatch.PrerequisiteResult{MayBegin: res.MayBegin, Reason: res.Reason}, err
		},
		Adhoc: &dispatch.AdhocDeps{RuntimeInputs: f.runtimeInputs(t), Capabilities: runcomposition.Capabilities{Gates: runcomposition.GateRunner(nil), Prompts: workflow.NewPromptContextExtractor()},
			EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
			TaskOwner:     f.adapter.Binding.PluginOwner, TaskCall: f.adapter.Call,
			ReferenceBootstrap: func(context.Context, *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
				return f.adapter.Bootstrap, nil
			},
		}}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: f.task, Executor: "fixture", Force: true}})
	if err != nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || engine.calls != 1 {
		t.Fatalf("fresh dispatch did not complete after ordinary claim release: %v", err)
	}
	t.Log("a fresh dispatch completed after ordinary claim release")
}

// Exercise the real provider and recovery journal with an exited fixture
// dispatcher. Model its absence independently of unrelated host processes.
func modernRecoveryFixture(t *testing.T, f *coordFixture) legacyBindingFixture {
	t.Helper()
	l := openFencedFixture(t, f, f.adapter.Call, func(*coordFixture, string) {})
	host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	op, err := adhoclease.NewOperation("dispatcher_identity", map[string]any{"binding_id": f.adapter.Binding.ID, "pid": 42, "birth": timefmt.Format(time.Now().Add(-time.Minute).UTC()), "uid": os.Geteuid(), "host": host})
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.openHostDB(t).Exec(`UPDATE adhoc_operations SET payload=?, request_digest=?, receipt=CAST(json_set(CAST(receipt AS TEXT),'$.digest',?) AS BLOB) WHERE kind='dispatcher_identity' AND lease_token=?`, []byte(op.Payload), op.Digest, op.Digest, f.adapter.Grant.Run.Lease.Token)
	if err != nil {
		t.Fatal(err)
	}
	census := &legacyCensus{table: procidentity.IndependentTable{Host: host, OperatorUID: int64(os.Geteuid())}}
	l.attachment.SetRecoveryCensusForTest(time.Unix(1, 0), census.capture)
	l.census = census
	return l
}

func TestInterruptedLaunchRechecksBeforeRelease(t *testing.T) {
	ctx := t.Context()
	f := prepareRecoveryClaim(t, "in_progress")
	l := modernRecoveryFixture(t, f)
	db := l.openHostDB(t)
	token := f.adapter.Grant.Run.Lease.Token
	leader := execproc.ProcessIdentity{PID: 81, ParentPID: 42, Group: 81, Birth: timefmt.Format(time.Now()), Nonce: uuid.NewString()}
	raw, err := json.Marshal([]execproc.ProcessIdentity{leader})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,owned_processes,updated_at)
 SELECT ?,lease_token,42,json_extract(CAST(payload AS TEXT),'$.value.birth'),'running',?,?
 FROM adhoc_operations WHERE kind='dispatcher_identity' AND lease_token=?`, leader.Nonce, raw, leader.Birth, token); err != nil {
		t.Fatal(err)
	}
	row := l.retained(t)
	req := adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: f.root, ExpectedRecord: row.Digest, Reason: "recover interrupted engine"}
	// A change to the roster alone must invalidate the listed digest.
	replaceRoster := func(roster []byte) {
		t.Helper()
		if _, err := db.Exec("UPDATE adhoc_execution_drains SET owned_processes=? WHERE execution_id=?", roster, leader.Nonce); err != nil {
			t.Fatal(err)
		}
	}
	changed := leader
	changed.Group, changed.PID = 91, 91
	changedRaw, err := json.Marshal([]execproc.ProcessIdentity{changed})
	if err != nil {
		t.Fatal(err)
	}
	replaceRoster(changedRaw)
	if _, _, err := l.attachment.BeginBindingRecovery(ctx, req); !errors.Is(err, adhoclease.ErrBindingRecoveryConflict) {
		t.Fatalf("stale listing: %v", err)
	}
	replaceRoster(raw)
	survivor := procidentity.NativeProcess{Process: execproc.ProcessIdentity{PID: 82, Group: 81, ParentPID: 1, Birth: leader.Birth}}
	l.census.table.Processes = []procidentity.NativeProcess{survivor}
	if _, _, err := l.attachment.BeginBindingRecovery(ctx, req); !errors.Is(err, adhoclease.ErrBindingDrainUnproven) || !strings.Contains(err.Error(), "PID 82") || !strings.Contains(err.Error(), "recovery-list") || l.retained(t).Digest != row.Digest {
		t.Fatalf("survivor admission: %v", err)
	}
	l.census.table.Processes = nil
	begin := func() *adhoclease.BindingRecovery {
		h, _, err := l.attachment.BeginBindingRecovery(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := begin()
	l.census.table.Processes = []procidentity.NativeProcess{survivor}
	if _, err := taskcoord.SettleBinding(ctx, h, l.settleOpen(f.adapter.Call)); !errors.Is(err, adhoclease.ErrBindingDrainUnproven) || f.count(t, "adhoc_task_guards") != 1 {
		t.Fatalf("signing with survivor: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE lease_token=? AND kind='release'`, token).Scan(&n); err != nil || n != 0 {
		t.Fatalf("issued %d releases: %v", n, err)
	}
	l.census.table.Processes = nil
	replaceRoster(changedRaw)
	if _, _, err := l.attachment.BeginBindingRecovery(ctx, req); !errors.Is(err, adhoclease.ErrBindingRecoveryConflict) {
		t.Fatalf("retry exchanged launch identity: %v", err)
	}
	replaceRoster(raw)
	// An earlier confirmed observation must not substitute for the one
	// admitted by this handle.
	h = begin()
	if _, err := db.Exec(`UPDATE adhoc_operations SET state='refused',receipt=NULL WHERE lease_token=? AND kind='recovery_observation' AND json_extract(CAST(payload AS TEXT),'$.value.attempt')=2`, token); err != nil {
		t.Fatal(err)
	}
	if _, err := taskcoord.SettleBinding(ctx, h, l.settleOpen(f.adapter.Call)); err == nil || f.count(t, "adhoc_task_guards") != 1 {
		t.Fatalf("released without this attempt's observation: %v", err)
	}
	result, err := taskcoord.SettleBinding(ctx, begin(), l.settleOpen(f.adapter.Call))
	if err != nil || !result.GuardAbsent || result.State != "confirmed" {
		t.Fatalf("retry: %v", err)
	}
	_, replayed, err := l.attachment.BeginBindingRecovery(ctx, req)
	if err != nil || replayed == nil || !replayed.Replayed || replayed.Receipt != result.Receipt {
		t.Fatalf("replay: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM adhoc_execution_drains WHERE lease_token=? AND phase='running' AND drain_receipt IS NULL`, token).Scan(&n); err != nil || n != 1 {
		t.Fatalf("changed launch: %d %v", n, err)
	}
}

func recoverClaim(t *testing.T, f *coordFixture) []string {
	t.Helper()
	ctx := t.Context()
	l := modernRecoveryFixture(t, f)
	row := l.retained(t)
	req := adhoclease.BindingRecoveryRequest{BindingID: row.ID, Source: f.root, ExpectedRecord: row.Digest, Reason: "fixture recovery"}
	h, _, err := l.attachment.BeginBindingRecovery(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	res, err := taskcoord.SettleBinding(ctx, h, l.settleOpen(f.adapter.Call))
	if err != nil || !res.GuardAbsent || res.State != "confirmed" {
		t.Fatal("settlement", err)
	}
	return []string{"adhoc", "recover-binding", row.ID, "--root", f.root, "--expected-record", row.Digest, "--reason", req.Reason}
}

func prepareRecoveryClaim(t *testing.T, state string) *coordFixture {
	t.Helper()
	f := newCoordFixture(t)
	ctx := t.Context()
	moveBindingToExitedOwner(t, f)
	if state == "design_ready" {
		hooks, r := prepareAdhocDesignPublication(t, f)
		if _, err := hooks.Invoke(ctx, r); err != nil {
			t.Fatal(err)
		}
		return f
	}
	dir := filepath.Join(f.root, ".weft")
	if err := os.Remove(filepath.Join(dir, "process.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "workflows"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflows", "default.yaml"), sdlc.MustRead("software-engineering"), 0600); err != nil {
		t.Fatal(err)
	}
	if state == "claimed_from_design" {
		if _, err := newRootTaskService(f.store, f.root).TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, ChangedBy: "planner"}); err != nil {
			t.Fatal(err)
		}
	}
	f.reserve(t)
	if err := f.adapter.Activate(ctx); err != nil {
		t.Fatal(err)
	}
	if state == "in_progress" {
		enterAdhocCheckedWork(t, f)
	}
	if state == "needs_design" {
		req, err := f.adapter.Request("state", service.AdhocTaskCommand{State: state})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.adapter.Execute(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestRecoveryPrintedCommands(t *testing.T) {
	if !nativeIdentityAvailable() {
		t.Skip("requires native dispatcher identity")
	}
	binary := filepath.Join(t.TempDir(), "weft")
	if err := e2ehost.BuildBinary(t.Context(), "../../..", binary, nil); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"claimed", "in_progress", "claimed_from_design", "design_ready", "needs_design"} {
		t.Run(state, func(t *testing.T) {
			f := prepareRecoveryClaim(t, state)
			replay := recoverClaim(t, f)
			gitfixture.Init(t, f.root, gitfixture.InitOptions{Files: map[string]string{".gitignore": ".weft/\n"}})
			for name, data := range map[string]string{"config.json": "{}", "daemon.yaml": "executors:\n - name: codex\n   adapter: codex\n   max_concurrent: 1\n"} {
				if err := os.WriteFile(filepath.Join(f.root, ".weft", name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			bin := t.TempDir()
			executortest.WriteFakeEngine(t, filepath.Join(bin, "codex"), executortest.WithReadinessArgv("#!/bin/sh\nexit 1\n", "login", "status"))
			run := func(args ...string) (string, error) {
				cmd := exec.CommandContext(t.Context(), binary, args...)
				cmd.Dir = f.root
				cmd.Env = append(f.environ(t), "PATH="+bin+":"+os.Getenv("PATH"), "WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS=1")
				out, err := cmd.Output()
				if failure, ok := err.(*exec.ExitError); ok {
					out = append(out, failure.Stderr...)
				}
				return string(out), err
			}
			text, err := run(replay...)
			if err != nil {
				t.Fatal(text)
			}
			raw, err := run(append(replay, "--json")...)
			var result adhoclease.BindingRecoveryResult
			if err != nil || json.Unmarshal([]byte(raw), &result) != nil {
				t.Fatal(raw)
			}
			want := "The run's hold is clear. In the original checkout, check `weft tasks get --task-id '" + f.task + "'`. If a claim remains, release it with `weft tasks release --task-id '" + f.task + "' --agent-id YOUR_ID --reason \"<why>\"` now that the run is settled. If that release is refused, an operator with live tenant_admin can run `weft tasks release --task-id '" + f.task + "' --agent-id YOUR_ID --override-by <operator> --override-reason \"<why>\"`."
			if !strings.HasPrefix(result.NextPolicy, want) || !strings.HasSuffix(text, result.NextPolicy+"\n") {
				t.Fatalf("missing neutral instructions: %s / %s", text, result.NextPolicy)
			}
			commands := func(message string) [][]string {
				t.Helper()
				var list [][]string
				for i, part := range strings.Split(message, "`") {
					if i%2 == 0 {
						continue
					}
					args, e := shlex.Split(strings.ReplaceAll(part, "YOUR_ID", "planner"))
					if e != nil || len(args) < 3 || args[0] != "weft" || args[1] != "tasks" {
						t.Fatalf("bad command %q", part)
					}
					list = append(list, args[1:])
				}
				return list
			}
			steps := commands(result.NextPolicy)
			if len(steps) != 4 || !slices.Equal(steps[3], []string{"tasks", "dispatch", "--task-id", f.task, "--placement", "adhoc", "--executor", "codex", "--workflow", "software-engineering", "--model", "fixture"}) {
				t.Fatal(result.NextPolicy)
			}
			if out, e := run(steps[0]...); e != nil || !strings.Contains(out, f.adapter.Binding.ActorID) {
				t.Fatal(out)
			}
			refusal, e := run(steps[1]...)
			var failure struct{ Code, Message string }
			code := "FORBIDDEN"
			if state == "needs_design" {
				code = "INVALID_PARAMS"
			}
			if e == nil || json.NewDecoder(strings.NewReader(refusal)).Decode(&failure) != nil || failure.Code != code {
				t.Fatal(refusal)
			}
			for _, bad := range []string{"--force", "waiver", "design_cleared", "--override-by"} {
				if strings.Contains(refusal, bad) {
					t.Fatal(refusal)
				}
			}
			advice := commands(failure.Message)
			if state != "needs_design" {
				if len(advice) != 1 {
					t.Fatal(refusal)
				}
				if strings.Contains(state, "design") && !slices.Equal(advice[0], []string{"tasks", "update", "--task-id", f.task, "--status", "needs_design", "--agent-id", "planner"}) {
					t.Fatal("design repair must use the caller's identity", advice)
				}
				if out, e := run(advice[0]...); e != nil {
					t.Fatal(out)
				}
				advice = advice[1:]
			}
			if len(advice) != 0 || !strings.Contains(failure.Message, "rerun instructions from recover-binding") {
				t.Fatal(refusal)
			}
			entry := "todo"
			if strings.Contains(state, "design") {
				entry = "needs_design"
			}
			task, e := f.store.GetTask(t.Context(), f.task)
			if e != nil || string(task.Status) != entry {
				t.Fatalf("entry=%+v %v", task, e)
			}
			// The fake fails after admission. Observe the new durable reservation.
			out, _ := run(steps[3]...)
			var actor string
			e = f.store.DB().QueryRow(`SELECT json_extract(CAST(receipt AS TEXT),'$.actor_id') FROM adhoc_effect_consumptions WHERE effect_kind='reserve' AND outcome='receipt' AND effect_phase='reserved' AND binding_id<>?`, f.adapter.Binding.ID).Scan(&actor)
			if e != nil || actor == "" || actor == f.adapter.Binding.ActorID || !strings.Contains(out, `state="`+entry+`"`) {
				t.Fatalf("fresh reserve: %v %s", e, out)
			}
			if entry == "needs_design" {
				ev, e := designapproval.EvaluateRequired(t.Context(), f.store, designapproval.PortsFromStore(f.store), f.task)
				if !errors.Is(e, model.ErrInvalid) || ev.Rule != "approved_design_required" {
					t.Fatalf("design requirement lost: %v", e)
				}
			}
		})
	}
}

func TestRecoveryReleaseRefusal(t *testing.T) {
	for _, scenario := range []string{"live", "unsettled", "named", "live_design", "settled", "settled_design", "stale", "lock", "session", "reservation"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			var f *coordFixture
			switch scenario {
			case "live", "unsettled", "named":
				f = newCoordFixture(t)
				switch scenario {
				case "live":
					f.reserve(t)
				case "unsettled":
					strandRetainedBinding(t, f)
				case "named":
					if _, err := newRootTaskService(f.store, f.root).Claim(ctx, f.task, "agent"); err != nil {
						t.Fatal(err)
					}
				}
			default:
				state := "claimed"
				if strings.HasSuffix(scenario, "_design") {
					state = "needs_design"
				}
				f = prepareRecoveryClaim(t, state)
				if scenario != "live_design" {
					if !nativeIdentityAvailable() {
						t.Skip("requires native dispatcher identity")
					}
					recoverClaim(t, f)
				}
				var err error
				switch scenario {
				case "stale":
					_, err = f.store.DB().Exec("UPDATE tasks SET claimed_at=? WHERE id=?", timefmt.Format(time.Now().Add(time.Hour)), f.task)
				case "lock":
					_, err = f.store.DB().Exec("UPDATE tasks SET locked_by=? WHERE id=?", "other", f.task)
				case "session":
					_, err = f.store.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "other", TaskID: f.task, RepoRoot: f.root, ExecutionSource: "manual"})
				case "reservation":
					_, err = f.store.DB().Exec(`INSERT INTO dispatch_session_reservations(preparation_id,request_digest,request,provider_namespace,task_id,repo_root,session_id,ownership_token,state,created_at,updated_at) VALUES('fixture','digest',X'00','local',?,?,'session','token','reserved',?,?)`, f.task, f.root, timefmt.Format(time.Now()), timefmt.Format(time.Now()))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			before, err := f.store.GetTask(ctx, f.task)
			if err != nil {
				t.Fatal(err)
			}
			_, err = newRootTaskService(f.store, f.root).Release(ctx, f.task, "planner", "")
			var mismatch *service.TaskOwnerMismatch
			if before.Status == model.TaskStatusNeedsDesign {
				if !errors.Is(err, model.ErrInvalid) {
					t.Fatal(err)
				}
			} else if !errors.As(err, &mismatch) || !errors.Is(err, model.ErrForbidden) {
				t.Fatal(err)
			}
			after, e := f.store.GetTask(ctx, f.task)
			if e != nil || after.ClaimedBy != before.ClaimedBy || after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatal("refusal changed task", e)
			}
			allowed := scenario == "settled" || scenario == "settled_design"
			if strings.Contains(err.Error(), "weft tasks dispatch") || strings.Contains(err.Error(), "rerun instructions from recover-binding") != allowed || strings.Contains(err.Error(), "*coordinator*") != (scenario == "settled") {
				t.Errorf("unexpected recovery advice: %v", err)
			}
			for _, bad := range []string{"design_cleared", "--force", "waiver", "--override-by"} {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("unsafe advice: %v", err)
				}
			}
			// Inspect the lock before finalization and exercise the actual work gate.
			if scenario == "settled_design" {
				b := f.adapter.Binding
				next, e := acquireFixtureBinding(ctx, admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")), f.host, f.root, f.task, b.PluginOwner, b.StoreID, "successor")
				if e != nil {
					t.Fatal(e)
				}
				f.adapter.Grant, f.adapter.Binding = next.Grant, next.Binding
				f.reserve(t)
				task, e := f.store.GetTask(ctx, f.task)
				if e != nil || task.ClaimedBy != "successor" || task.LockedBy != "successor" {
					t.Fatal("new actor did not own the reservation", e)
				}
				if e = f.adapter.Activate(ctx); e != nil {
					t.Fatal(e)
				}
				req, e := f.adapter.Request("state", service.AdhocTaskCommand{From: "claimed", State: "in_progress"})
				if e != nil {
					t.Fatal(e)
				}
				if _, e = f.adapter.Execute(ctx, req); e == nil || !strings.Contains(e.Error(), "approved_design_required") {
					t.Fatalf("expected approval refusal, got %v", e)
				}
			}
		})
	}
}
