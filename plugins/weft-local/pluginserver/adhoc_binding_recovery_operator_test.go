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

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
	localprovider "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/workflow"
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
	record, _, err := j.Resolve(ctx, admissionstore.Candidate{Scope: "fixture", Kind: "enqueue", Key: key, Digest: "fixture", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, uuid.NewString)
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
	if audit := result.Receipt.OperationID; audit != attachment.BindingRecoveryOperationID(row.ID) || !strings.Contains(result.NextPolicy, "release, then re-claim or reopen") {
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
