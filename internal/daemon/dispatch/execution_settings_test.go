//go:build unix

package dispatch_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/process"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestPoolQueueConversionPreservesExecutionSettings(t *testing.T) {
	for _, block := range []string{"{}", "{engine: native}", "{model: fixture}", "{options: {model_reasoning_effort: high}}", "{session_affinity: alpha}"} {
		t.Run(block, func(t *testing.T) {
			req := dispatch.EnqueueRequest{TaskID: "fixture", RequiredEngine: "native", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m"}, Workflow: &dispatch.WorkflowEnqueueSpec{ProcessName: "opaque", ProcessYAML: "process: {name: opaque}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: " + block + "\n"}}
			// A declaration without the settings contract is a contract error.
			_, err := dispatch.LocalQueueSpecFromRequest(req)
			var refusal *coreexecutor.ExecutionPlacementError
			if !errors.As(err, &refusal) || refusal.Reason != coreexecutor.ExecutionContractUnsupported {
				t.Fatalf("pool silently accepted an unversioned declaration: %v", err)
			}
			req.Contract.ExecutionSettingsVersion = coreexecutor.ExecutionSettingsVersion
			req.Contract.ExecutorOptions = map[string]string{"model_reasoning_effort": "medium"}
			req.Contract.ExecutorDefaults = coreexecutor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Model: "frozen", Options: map[string]string{"model_reasoning_effort": "high"}}}
			spec, err := dispatch.LocalQueueSpecFromRequest(req)
			if err != nil {
				t.Fatalf("supported pool declaration refused: %v", err)
			}
			req.Contract.ExecutorOptions["model_reasoning_effort"] = "low"
			req.Contract.ExecutorDefaults["native"].Options["model_reasoning_effort"] = "low"
			if spec.Contract.ExecutionSettingsVersion != 1 || spec.Contract.ExecutorOptions["model_reasoning_effort"] != "medium" || spec.Contract.ExecutorDefaults["native"].Model != "frozen" || spec.Contract.ExecutorDefaults["native"].Options["model_reasoning_effort"] != "high" {
				t.Fatalf("pool conversion lost or aliased execution settings: %+v", spec.Contract)
			}
		})
	}
	req := dispatch.EnqueueRequest{TaskID: "fixture", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m"}}
	if err := json.Unmarshal([]byte(`{"execution_timeout":"1m","executor_options":{"model_reasoning_effort":"high"}}`), &req.Contract); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.LocalQueueSpecFromRequest(req); err == nil {
		t.Fatal("pool silently dropped executor options")
	}
}

func TestPoolExecutionCapabilityBeforeEffects(t *testing.T) {
	for _, block := range []string{"{}", "{model: fixture}", "{session_affinity: alpha}"} {
		t.Run(block, func(t *testing.T) {
			root := t.TempDir()
			provider := process.NewProcessProviderFromMap(map[string][]byte{"opaque": []byte("process: {name: opaque, version: '1'}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: " + block + "\n  - name: omega\n    terminal: true\n    terminal_kind: success\ntransitions:\n  - {from: alpha, to: [omega]}\n")})
			resolver, err := process.NewProcessResolver(t.Context(), root, provider)
			if err != nil {
				t.Fatal(err)
			}
			// A provider that does not attest execution support cannot run the
			// declared start; the refusal precedes every effect.
			c := &collaborators{}
			s := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Enqueuer: c, WorkSessionBeginner: c, TaskCreator: adhoctest.PanicTaskCreator{}})
			prepared, err := s.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "native", Workflow: "opaque"}, dispatch.ConfigSnapshot{})
			requirePoolStageUnsupported(t, err, "alpha")
			if prepared != nil || len(c.effects) != 0 {
				t.Fatalf("effects before refusal: %v", c.effects)
			}
			if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
				t.Fatalf("refused request created admission database: %v", err)
			}
			// A capable provider prepares the task with the frozen contract.
			c = &collaborators{}
			s = dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Enqueuer: capablePoolEnqueuer{c}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}})
			prepared, err = s.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "native", Workflow: "opaque"}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatalf("supported pool execution refused: %v", err)
			}
			defer prepared.FinalizeSession(t.Context())
			if _, err = prepared.Submit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(c.requests) != 1 || c.requests[0].Contract.ExecutionSettingsVersion != coreexecutor.ExecutionSettingsVersion {
				t.Fatalf("supported pool request lost its contract: %+v", c.requests)
			}
		})
	}
}

func TestExecutionDefaultsSnapshotIsolation(t *testing.T) {
	original := coreexecutor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Options: map[string]string{"effort": "high"}}}
	source := dispatch.ConfigSnapshot{ExecutorDefaults: original}
	service := dispatch.NewService(dispatch.Deps{BootConfig: source})
	first, err := service.SnapshotConfig()
	if err != nil {
		t.Fatal(err)
	}
	first.ExecutorDefaults["native"].Options["effort"] = "low"
	second, err := service.SnapshotConfig()
	if err != nil {
		t.Fatal(err)
	}
	if second.ExecutorDefaults["native"].Options["effort"] != "high" {
		t.Fatal("snapshot leaked mutation")
	}
}

func TestExecutionDefaultsFrozenOnAdmission(t *testing.T) {
	root, _, _, authority, deps := adhoctest.New(t, true)
	authority.ExecutionSettingsVersion = 1
	snapshot := coreexecutor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex", Model: "fixture", Options: map[string]string{"model_reasoning_effort": "high"}}}
	reads := 0
	deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
		reads++
		return dispatch.ConfigSnapshot{ExecutorDefaults: snapshot}, nil
	}
	service := dispatch.NewService(deps)
	cfg, err := service.SnapshotConfig()
	if err != nil {
		t.Fatal(err)
	}
	input := adhoctest.Input()
	input.AdmissionKey = "frozen-execution"
	prepared, err := service.PrepareDispatch(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	snapshot["fixture"].Options["model_reasoning_effort"] = "low"
	cfg.ExecutorDefaults["fixture"].Options["model_reasoning_effort"] = "medium"
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var frozen []byte
	if err := db.QueryRow("SELECT frozen_request FROM dispatch_admissions WHERE operation_key=?", input.AdmissionKey).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	if reads != 1 || !strings.Contains(string(frozen), `"model_reasoning_effort":"high"`) || strings.Contains(string(frozen), `"model_reasoning_effort":"low"`) {
		t.Fatalf("admission not frozen: reads=%d %s", reads, frozen)
	}
}

func TestLegacyPoolExecutionPayloadUnchanged(t *testing.T) {
	empty := dispatch.ConfigSnapshot{}
	data, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"AllowCrossDirectory":false,"ExecutionTimeout":0}` {
		t.Fatalf("legacy snapshot changed: %s", data)
	}
	contract := daemonproto.EnqueueContract{ExecutionTimeout: "1m", RevisionBudget: 10, Model: "fixture"}
	data, err = json.Marshal(contract)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"execution_timeout":"1m","revision_budget":10,"model":"fixture"}` {
		t.Fatalf("legacy pool contract changed: %s", data)
	}
}

func poolExecutionWorkflow(block string) string {
	execution := ""
	if block != "" {
		execution = "    execution: " + block + "\n"
	}
	return "process: {name: simple-pipeline, version: '1'}\ninitial: alpha\nstates:\n  - {name: alpha, executor_action: compose}\n  - name: beta\n    executor_action: apply\n" + execution + "  - {name: omega, terminal: true, terminal_kind: success}\ntransitions:\n  - {from: alpha, to: [beta]}\n  - {from: beta, to: [omega]}\n"
}
func executionResolver(t *testing.T, root, block string) *process.ProcessResolver {
	t.Helper()
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": []byte(poolExecutionWorkflow(block))}))
	if err != nil {
		t.Fatal(err)
	}
	return resolver
}

// requirePoolStageUnsupported: a provider without staged execution keeps the
// legacy contract, which refuses the declared stage the run cannot avoid.
func requirePoolStageUnsupported(t *testing.T, err error, state string) {
	t.Helper()
	var refusal *coreexecutor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != coreexecutor.ExecutionContractUnsupported || refusal.Placement != "pool" || refusal.State != state {
		t.Errorf("expected pool contract refusal at required stage %s; got %v", state, err)
	}
}

func requirePoolExecutionUnsupported(t *testing.T, err error, capability string) {
	t.Helper()
	var refusal *coreexecutor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != coreexecutor.ExecutionContractUnsupported || refusal.Placement != "pool" || refusal.Capability != capability {
		t.Errorf("expected typed pool %s contract refusal; got %v", capability, err)
	}
}

// capableSafetyQueue is the replay fixture's queue attesting v1 pool support.
type capableSafetyQueue struct{ *safetyQueue }

func (capableSafetyQueue) ValidateExecutionContract(_ context.Context, r dispatch.EnqueueRequest) error {
	return dispatch.ValidatePoolExecutionSupport(r, 1, 1, 1)
}

func TestPoolExecutionSettingsWithoutAffinity(t *testing.T) {
	for _, block := range []string{"{}", "{engine: engine}", "{model: fixture}", "{options: {effort: high}}"} {
		t.Run(block, func(t *testing.T) {
			root := t.TempDir()
			c := &collaborators{}
			svc := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: executionResolver(t, root, block), Enqueuer: c, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}})
			prepared, err := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "engine", Workflow: "simple-pipeline"}, dispatch.ConfigSnapshot{})
			if prepared != nil {
				defer prepared.FinalizeSession(t.Context())
				t.Error("unsupported provider returned a prepared attempt for later-state execution settings")
			}
			requirePoolStageUnsupported(t, err, "beta")
			if len(c.effects) != 0 {
				t.Errorf("pool effects before refusal: %v", c.effects)
			}
			if _, e := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !errors.Is(e, os.ErrNotExist) {
				t.Errorf("pool refusal created admission store: %v", e)
			}
			// Later-state settings without affinity run on a capable provider,
			// with the baseline defaults frozen by value.
			c = &collaborators{}
			defaults := coreexecutor.ExecutionSettingsSnapshot{"engine": {Adapter: "codex", Model: "frozen"}}
			svc = dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: executionResolver(t, root, block), Enqueuer: capablePoolEnqueuer{c}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}})
			prepared, err = svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "engine", Workflow: "simple-pipeline"}, dispatch.ConfigSnapshot{ExecutorDefaults: defaults})
			if err != nil {
				t.Fatalf("supported settings without affinity refused: %v", err)
			}
			defer prepared.FinalizeSession(t.Context())
			defaults["engine"] = coreexecutor.ExecutorDefaults{Adapter: "codex", Model: "changed"}
			if _, err = prepared.Submit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(c.requests) != 1 || c.requests[0].Contract.ExecutionSettingsVersion != 1 || c.requests[0].Contract.ExecutorDefaults["engine"].Model != "frozen" {
				t.Fatalf("settings contract not frozen: %+v", c.requests)
			}
		})
	}
	for _, redispatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "enqueue_options", true: "redispatch_options"}[redispatch], func(t *testing.T) {
			d, ss, q := safetyFixture(t)
			cfg := dispatch.ConfigSnapshot{ExecutorDefaults: coreexecutor.ExecutionSettingsSnapshot{"engine": {Adapter: "codex", Options: map[string]string{"effort": "high"}}}}
			prepared, err := prepareExecutionPool(t.Context(), dispatch.NewService(d), redispatch, cfg, "explicit-options")
			if prepared != nil {
				defer prepared.FinalizeSession(t.Context())
				t.Error("unsupported provider returned a prepared attempt with daemon options")
			}
			requirePoolExecutionUnsupported(t, err, "execution_contract")
			if ss.count != 0 || ss.ends != 0 || q.count() != 0 {
				t.Errorf("pool options caused session/queue effects: begins=%d ends=%d submits=%d", ss.count, ss.ends, q.count())
			}
			if _, e := os.Stat(filepath.Join(d.ProjectRoot, "daemon.db")); !errors.Is(e, os.ErrNotExist) {
				t.Errorf("pool options created admission store: %v", e)
			}
			d.Enqueuer = capableSafetyQueue{q}
			prepared, err = prepareExecutionPool(t.Context(), dispatch.NewService(d), redispatch, cfg, "explicit-options")
			if err != nil {
				t.Fatalf("supported pool options refused: %v", err)
			}
			defer prepared.FinalizeSession(t.Context())
			db := executionDatabase(t, filepath.Join(d.ProjectRoot, "daemon.db"))
			var frozen struct{ Request dispatch.EnqueueRequest }
			if err = json.Unmarshal(readExecutionAdmission(t, db, "explicit-options").Frozen, &frozen); err != nil {
				t.Fatal(err)
			}
			if frozen.Request.Contract.ExecutionSettingsVersion != 1 || frozen.Request.Contract.ExecutorDefaults["engine"].Options["effort"] != "high" {
				t.Fatalf("daemon options not frozen into the admission: %+v", frozen.Request.Contract)
			}
		})
	}
	t.Run("unselected_options_preserve_legacy", func(t *testing.T) {
		d, _, q := safetyFixture(t)
		svc := dispatch.NewService(d)
		cfg := dispatch.ConfigSnapshot{ExecutorDefaults: coreexecutor.ExecutionSettingsSnapshot{"other": {Adapter: "codex", Options: map[string]string{"effort": "high"}}}}
		prepared, err := prepareExecutionPool(t.Context(), svc, false, cfg, "legacy-control")
		if err != nil {
			t.Fatal("unselected options changed legacy preparation", err)
		}
		defer prepared.FinalizeSession(t.Context())
		db := executionDatabase(t, filepath.Join(d.ProjectRoot, "daemon.db"))
		snapshot := readExecutionAdmission(t, db, "legacy-control")
		var frozen struct{ Request dispatch.EnqueueRequest }
		if err = json.Unmarshal(snapshot.Frozen, &frozen); err != nil {
			t.Fatal(err)
		}
		if frozen.Request.Contract.Model != "model" || frozen.Request.Contract.ExecutorDefaults != nil || frozen.Request.Contract.ExecutorOptions != nil || frozen.Request.Contract.ExecutionSettingsVersion != 0 || q.count() != 0 {
			t.Fatal("legacy contract acquired new execution settings", frozen.Request.Contract)
		}
	})
}

type executionPrepared interface{ FinalizeSession(context.Context) }

func prepareExecutionPool(ctx context.Context, svc *dispatch.Service, redispatch bool, cfg dispatch.ConfigSnapshot, key string) (executionPrepared, error) {
	if redispatch {
		p, err := svc.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task", Model: "model", Executor: "engine", AdmissionKey: key}, cfg)
		if err != nil {
			return nil, err
		}
		return p, nil
	}
	p, err := svc.PrepareEnqueue(ctx, dispatch.EnqueueInput{TaskID: "task", Prompt: "payload", Model: "model", Executor: "engine", AdmissionKey: key}, cfg)
	if err != nil {
		return nil, err
	}
	return p, nil
}
func executionDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	})
	return db
}

type executionAdmission struct {
	Frozen                            []byte
	Digest, Run, ProviderKey, Session string
	Rows                              int
}

func readExecutionAdmission(t *testing.T, db *sql.DB, key string) executionAdmission {
	t.Helper()
	var row executionAdmission
	if err := db.QueryRowContext(t.Context(), `SELECT frozen_request,input_digest,run_id,provider_admission_key,session_ref FROM dispatch_admissions WHERE operation_key=?`, key).Scan(&row.Frozen, &row.Digest, &row.Run, &row.ProviderKey, &row.Session); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM dispatch_admissions`).Scan(&row.Rows); err != nil {
		t.Fatal(err)
	}
	var stateTables int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('run_states','_run_state_meta')`).Scan(&stateTables); err != nil {
		t.Fatal(err)
	}
	if stateTables != 0 {
		t.Error("pool path opened RunState storage")
	}
	return row
}
func TestPoolExecutionReplayAndRedispatch(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "enqueue_replay", true: "redispatch_replay"}[redispatch], func(t *testing.T) {
			d, ss, q := safetyFixture(t)
			svc := dispatch.NewService(d)
			const key = "execution-replay"
			first, err := prepareExecutionPool(t.Context(), svc, redispatch, dispatch.ConfigSnapshot{}, key)
			if err != nil {
				t.Fatal(err)
			}
			defer first.FinalizeSession(t.Context())
			db := executionDatabase(t, filepath.Join(d.ProjectRoot, "daemon.db"))
			original := readExecutionAdmission(t, db, key)
			begins, ends, submits := ss.count, ss.ends, q.count()
			control, err := prepareExecutionPool(t.Context(), svc, redispatch, dispatch.ConfigSnapshot{}, key)
			if err != nil {
				t.Fatal("legacy replay control", err)
			}
			defer control.FinalizeSession(t.Context())
			if current := readExecutionAdmission(t, db, key); !reflect.DeepEqual(current, original) || ss.count != begins || ss.ends != ends || q.count() != submits {
				t.Fatalf("legacy replay changed identity=%t begins=%d/%d ends=%d/%d submits=%d/%d", !reflect.DeepEqual(current, original), ss.count, begins, ss.ends, ends, q.count(), submits)
			}
			// Model an older producer's recorded request with a declaration in a later state.
			var frozen map[string]json.RawMessage
			if err = json.Unmarshal(original.Frozen, &frozen); err != nil {
				t.Fatal(err)
			}
			var request dispatch.EnqueueRequest
			if err = json.Unmarshal(frozen["Request"], &request); err != nil {
				t.Fatal(err)
			}
			request.Workflow = &dispatch.WorkflowEnqueueSpec{ProcessName: "simple-pipeline", ProcessYAML: poolExecutionWorkflow("{model: fixture}"), StartState: "alpha", TargetState: "omega"}
			frozen["Request"], err = json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			injected, err := json.Marshal(frozen)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.ExecContext(t.Context(), `UPDATE dispatch_admissions SET frozen_request=? WHERE operation_key=?`, injected, key); err != nil {
				t.Fatal(err)
			}
			before := readExecutionAdmission(t, db, key)
			probe := d.Hydration.Lifecycle.(*redispatchProbe)
			probe.effects = nil
			prepared, err := prepareExecutionPool(t.Context(), svc, redispatch, dispatch.ConfigSnapshot{}, key)
			if prepared != nil {
				defer prepared.FinalizeSession(t.Context())
				t.Error("recorded pool settings replay returned a prepared attempt")
			}
			// The older request has no settings contract: a contract error, not
			// a silent upgrade from current defaults.
			requirePoolExecutionUnsupported(t, err, "stage_execution_settings")
			after := readExecutionAdmission(t, db, key)
			if !reflect.DeepEqual(after, before) || !bytes.Equal(after.Frozen, injected) {
				t.Error("refusal rewrote recorded admission or minted a replacement")
			}
			if ss.count != begins || ss.ends != ends || q.count() != submits || len(probe.effects) != 0 {
				t.Errorf("replay refusal caused dependent effects: begins=%d ends=%d submits=%d effects=%v", ss.count, ss.ends, q.count(), probe.effects)
			}
		})
	}
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh_redispatch", true: "rejected_replacement"}[replacement], func(t *testing.T) {
			d, ss, q := safetyFixture(t)
			const key = "execution-redispatch"
			var before executionAdmission
			var db *sql.DB
			if replacement {
				q.set(testSubmissionRefusal{errors.New("definite rejection")})
				prepared, err := dispatch.NewService(d).PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model", Executor: "engine", AdmissionKey: key}, dispatch.ConfigSnapshot{})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = prepared.Submit(t.Context()); err == nil {
					t.Fatal("replacement fixture did not reject submission")
				}
				prepared.FinalizeSession(t.Context())
				db = executionDatabase(t, filepath.Join(d.ProjectRoot, "daemon.db"))
				before = readExecutionAdmission(t, db, key)
			}
			d.ProcessResolver = executionResolver(t, d.ProjectRoot, "{model: fixture}")
			probe := d.Hydration.Lifecycle.(*redispatchProbe)
			probe.effects = nil
			begins, ends, submits := ss.count, ss.ends, q.count()
			prepared, err := prepareExecutionPool(t.Context(), dispatch.NewService(d), true, dispatch.ConfigSnapshot{}, key)
			if prepared != nil {
				defer prepared.FinalizeSession(t.Context())
				t.Error("redispatch to an unsupported provider reached admission")
			}
			requirePoolStageUnsupported(t, err, "beta")
			// Resolved settings refuse before even creating a preliminary session.
			if ss.count != begins || ss.ends != ends || q.count() != submits {
				t.Errorf("refusal caused effects: begins=%d/%d ends=%d/%d submits=%d/%d", ss.count, begins, ss.ends, ends, q.count(), submits)
			}
			for _, effect := range probe.effects {
				if effect == "reopen" || effect == "restore" || effect == "submit" || effect == "resolve" {
					t.Errorf("redispatch refusal caused %s", effect)
				}
			}
			if replacement {
				if after := readExecutionAdmission(t, db, key); !reflect.DeepEqual(after, before) {
					t.Error("refused replacement changed admission")
				}
			} else {
				if _, e := os.Stat(filepath.Join(d.ProjectRoot, "daemon.db")); !errors.Is(e, os.ErrNotExist) {
					t.Errorf("refused redispatch initialized admission storage: %v", e)
				}
			}
			// A capable provider admits the redispatch as a new run with the
			// settings contract frozen from this attempt.
			q.set(nil)
			d.Enqueuer = capableSafetyQueue{q}
			prepared, err = prepareExecutionPool(t.Context(), dispatch.NewService(d), true, dispatch.ConfigSnapshot{}, key)
			if err != nil {
				t.Fatalf("supported redispatch refused: %v", err)
			}
			defer prepared.FinalizeSession(t.Context())
			if db == nil {
				db = executionDatabase(t, filepath.Join(d.ProjectRoot, "daemon.db"))
			}
			admitted := readExecutionAdmission(t, db, key)
			var frozen struct{ Request dispatch.EnqueueRequest }
			if err = json.Unmarshal(admitted.Frozen, &frozen); err != nil {
				t.Fatal(err)
			}
			if frozen.Request.Contract.ExecutionSettingsVersion != 1 || replacement && admitted.Run == before.Run {
				t.Fatalf("redispatch admission: contract=%+v replaced run=%v", frozen.Request.Contract, replacement && admitted.Run == before.Run)
			}
		})
	}
}

func TestPoolPromptArtifactInitialCapability(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	raw := `process: {name: opaque, version: '1'}
initial: alpha
states:
 - name: alpha
   executor_action: compose
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
`
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"opaque": []byte(raw)}))
	if err != nil {
		t.Fatal(err)
	}
	// A provider serving settings and run state but not pool artifact hooks
	// refuses an initial output stage before task creation.
	c := &collaborators{}
	svc := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Enqueuer: poolSupportEnqueuer{c, 0}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}})
	prepared, err := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "native", Workflow: "opaque"}, dispatch.ConfigSnapshot{})
	if prepared != nil {
		defer prepared.FinalizeSession(t.Context())
	}
	requirePoolStageUnsupported(t, err, "alpha")
	if prepared != nil || len(c.effects) != 0 {
		t.Fatalf("effects before refusal (including task creation): %v", c.effects)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
		t.Fatalf("refusal created admission database: %v", err)
	}
	// A provider serving pool artifact hooks admits the same prompt.
	c = &collaborators{}
	svc = dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Enqueuer: poolSupportEnqueuer{c, 1}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}})
	prepared, err = svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "native", Workflow: "opaque"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatalf("supported artifact prompt refused: %v", err)
	}
	prepared.FinalizeSession(t.Context())
}

// poolSupportEnqueuer attests settings and run state, and artifact hooks only
// when artifacts is 1.
type poolSupportEnqueuer struct {
	*collaborators
	artifacts int
}

func (e poolSupportEnqueuer) ValidateExecutionContract(_ context.Context, r dispatch.EnqueueRequest) error {
	return dispatch.ValidatePoolExecutionSupport(r, 1, 1, e.artifacts)
}
