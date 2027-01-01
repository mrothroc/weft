package pluginserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

const coordinationFixtureProcess = `process: {name: coordination-fixture}
initial: todo
states:
 - {name: todo}
 - {name: claimed}
 - {name: in_progress}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: blocked, terminal: true, terminal_kind: failure}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress, completed, blocked, escalated]}
 - {from: in_progress, to: [completed, blocked, escalated]}
`

type coordFixture struct {
	root, runtime, task string
	store               *sqlite.SQLiteStore
	registry            *Registry
	plugin              *weftlocal.Plugin
	host                *adhoclease.Store
	adapter             *taskcoord.Adapter
	inputs              runtimepath.Inputs
}

func newCoordFixture(t *testing.T, legacy ...bool) *coordFixture {
	t.Helper()
	return newCoordFixtureWithProcess(t, coordinationFixtureProcess, legacy...)
}

func newCoordCheckedWorkFixture(t *testing.T) *coordFixture {
	t.Helper()
	workflow := strings.Replace(coordinationFixtureProcess, "{name: in_progress}", "{name: in_progress, executor_action: execute}", 1)
	return newCoordFixtureWithProcess(t, workflow)
}

func newCoordFixtureWithProcess(t *testing.T, workflow string, legacy ...bool) *coordFixture {
	return newCoordFixtureWithOptions(t, workflow, nil, legacy...)
}
func newCoordFixtureWithOptions(t *testing.T, workflow string, options []weftlocal.Option, legacy ...bool) *coordFixture {
	t.Helper()
	// This test composition root owns every path and the child environment.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "source")
	runtime := filepath.Join(base, "runtime")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = physical
	inputs := runtimepath.Inputs{RuntimeDir: runtime, AuthorityDir: filepath.Join(base, "authority"), Home: filepath.Join(base, "home"), TempDir: base}
	for _, dir := range []string{inputs.Home, inputs.AuthorityDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	selected := map[string]string{"HOME": inputs.Home, "USERPROFILE": inputs.Home, runtimepath.Env: inputs.RuntimeDir, runtimepath.AuthorityEnv: inputs.AuthorityDir, "TMPDIR": inputs.TempDir}
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if _, replaced := selected[key]; !replaced {
			inputs.Environment = append(inputs.Environment, value)
		}
	}
	for _, key := range []string{"HOME", "USERPROFILE", runtimepath.Env, runtimepath.AuthorityEnv, "TMPDIR"} {
		inputs.Environment = append(inputs.Environment, key+"="+selected[key])
	}
	inputs = copyCoordInputs(t, inputs)
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	if len(legacy) > 0 && legacy[0] {
		historical, err := os.ReadFile("../internal/storage/sqlite/testdata/schema_v61.sql")
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "sdlc.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ExecContext(t.Context(), string(historical))
		if err = errors.Join(err, db.Close()); err != nil {
			t.Fatal(err)
		}
	}
	store, err := storeinit.OpenSQLite(filepath.Join(root, ".weft", "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	s := store.(*sqlite.SQLiteStore)
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "coordination", ProcessName: "coordination-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	svc := newRootTaskService(s, root)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "exclusive coordination fixture"})
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", append(options, weftlocal.WithStore(s), weftlocal.WithProjectRoot(root), weftlocal.WithRuntimeInputs(inputs))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plugin.Close(); err != nil {
			t.Error(err)
		}
	})
	registry := NewRegistry()
	path := filepath.Join(root, ".weft", "daemon.db")
	if len(legacy) > 0 && legacy[0] {
		adhoclegacy.CreateJournal(t, path)
	}
	journal := admissionstore.New(path)
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "fixture", Kind: "enqueue", Key: "adhoc-key", Digest: "fixture-digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "adhoc-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	authorityConfig, err := admissionstore.New(path).AdhocConfig(t.Context(), layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	host, err := adhoclease.Open(t.Context(), authorityConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	})
	grant, err := host.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: root, TaskRef: task.ID, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	id, err := sqlite.AdhocStoreID(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := host.RequestTaskBinding(t.Context(), grant, "weft-local", id, "fixture-actor")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := host.ReferenceKeys(t.Context(), "weft-local")
	if err != nil {
		t.Fatal(err)
	}
	registerTaskAdhocHandlers(t, registry, plugin, daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: "weft-local", Keys: keys}, nil)
	var scope daemonproto.AdhocEffectScope
	if err = s.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		scope, e = sqlite.AdhocTaskScope(t.Context(), tx, daemonproto.AdhocAttachmentScope{Audience: "weft-local", ProviderNamespace: "local:" + id, StoreID: id, ProviderPartition: "local", SourceRoot: root}, task.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	a := &taskcoord.Adapter{Authority: host, Grant: grant, Binding: binding, Scope: scope, Bootstrap: daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: "weft-local", Keys: keys}, Call: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return registry.HandleRequest(ctx, "fixture-request", hostproto.ComponentDaemon, method, raw)
	}}
	return &coordFixture{root: root, runtime: runtime, task: task.ID, store: s, registry: registry, plugin: plugin, host: host, adapter: a, inputs: copyCoordInputs(t, inputs)}
}
func (f *coordFixture) request(t *testing.T, kind string) daemonproto.AdhocEffectParams {
	t.Helper()
	command := service.AdhocTaskCommand{Message: "fixture"}
	if kind == "complete" {
		// A completion effect always carries the completed run's result; the
		// provider refuses one that does not.
		command.Result = &executor.RunResult{Success: true}
	}
	p, err := f.adapter.Request(kind, command)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// issue stops at durable host admission, before provider delivery.
func (f *coordFixture) issue(t *testing.T, p daemonproto.AdhocEffectParams) daemonproto.AdhocEffectParams {
	t.Helper()
	issued, err := f.host.IssueTaskEffect(t.Context(), f.adapter.Grant, f.adapter.Binding, adhoclease.TaskEffectRequest{VerificationKeys: f.adapter.Bootstrap.Keys, Scope: f.adapter.Scope, OperationID: p.Operation.OperationID, Kind: p.Operation.Kind, Command: p.Operation.Command})
	if err != nil {
		t.Fatal(err)
	}
	return issued
}
func (f *coordFixture) enqueue(t *testing.T) *sqlite.SQLiteTaskLeaser {
	t.Helper()
	l := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "fixture-pool", f.root, []string{"codex", "engine"})
	if err := l.Enqueue(t.Context(), sqlite.QueueTaskRecord{TaskID: f.task, ProjectRoot: f.root, AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), RawPayload: []byte(`{"required_engine":"engine","task_spec":{"prompt":"fixture"}}`)}); err != nil {
		t.Fatal(err)
	}
	return l
}
func (f *coordFixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func (f *coordFixture) reserve(t *testing.T) daemonproto.AdhocEffectParams {
	t.Helper()
	p := f.request(t, "reserve")
	r, err := f.adapter.Execute(t.Context(), p)
	if err != nil || r.Phase != "reserved" {
		t.Fatalf("reserve=%+v %v", r, err)
	}
	return p
}
func TestAdhocTaskGuardBlocksPoolAndDirectMutation(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	l := f.enqueue(t)
	f.reserve(t)
	if got, err := l.LeaseTask(t.Context()); got != nil || (!errors.Is(err, sqlite.ErrQueueEmpty) && err != nil) {
		t.Fatalf("pool acquired guarded task: %+v %v", got, err)
	}
	task, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	empty := ""
	if _, err := f.store.UpdateTask(t.Context(), f.task, model.UpdateTaskData{LockedBy: &empty, ExpectedUpdatedAt: &task.UpdatedAt}); err == nil {
		t.Fatal("ordinary mutation erased exclusive lock")
	}
	if _, err := newRootTaskService(f.store, f.root).UnlockLegacyCompletionLock(t.Context(), f.task, "fixture-actor", "coordinator", "operator", "fixture"); err == nil {
		t.Fatal("legacy unlock erased ad hoc protection")
	}
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("guard was lost")
	}
}
func TestPoolGrantRefusesAdhocReservation(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	l := f.enqueue(t)
	grant, err := l.LeaseTask(t.Context())
	if err != nil || grant == nil {
		t.Fatalf("pool positive control: %v", err)
	}
	r, err := f.adapter.Execute(t.Context(), f.request(t, "reserve"))
	if err == nil || r.Phase != "refused" {
		t.Fatalf("reservation took pool's task: %+v %v", r, err)
	}
	if f.count(t, "adhoc_task_guards") != 0 {
		t.Fatal("refused reservation committed a guard")
	}
}
func TestAdhocDeferredUnlockKeepsTaskGuard(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	l := f.enqueue(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.adapter.UnlockTask(t.Context(), f.task, "fixture-actor"); err != nil {
		t.Fatal(err)
	}
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("deferred unlock physically released task")
	}
	if got, _ := l.LeaseTask(t.Context()); got != nil {
		t.Fatal("pool acquired before fencing/drain")
	}
	release := f.request(t, "release")
	if _, err := f.adapter.Execute(t.Context(), release); err == nil {
		t.Fatal("unfenced release was accepted")
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	r, err := f.adapter.Execute(t.Context(), release)
	if err != nil || r.Phase != "closed" {
		t.Fatalf("release=%+v %v", r, err)
	}
	if f.count(t, "adhoc_task_guards") != 0 {
		t.Fatal("drained fenced guard retained")
	}
	if got, err := l.LeaseTask(t.Context()); err != nil || got == nil {
		t.Fatalf("pool stayed excluded after exact release: %v", err)
	}
}
func TestAdhocCrashRecoveryExactReceipts(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"grant-before-reserve", "reserved-before-activation", "terminal-before-release"} {
		t.Run(point, func(t *testing.T) {
			f := newCoordCheckedWorkFixture(t)
			p := f.request(t, "reserve")
			if point == "grant-before-reserve" {
				if err := f.host.RecordIntent(t.Context(), f.adapter.Grant, taskcoord.Operation(p), adhoclease.Acquiring); err != nil {
					t.Fatal(err)
				}
				if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
					t.Fatal(err)
				}
				if err := f.host.AbandonUnadmitted(t.Context(), f.adapter.Grant, f.adapter.Binding, taskcoord.Operation(p)); err != nil {
					t.Fatal(err)
				}
				if f.count(t, "adhoc_task_guards") != 0 {
					t.Fatal("pre-reserve crash created task policy")
				}
				return
			}
			// Commit on the receiver, lose its response, then use the original right.
			p = f.issue(t, p)
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.registry.HandleRequest(t.Context(), "lost", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocReserve, raw); err != nil {
				t.Fatal(err)
			}
			if _, err := f.adapter.Inspect(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			if point == "terminal-before-release" {
				if err := f.adapter.Activate(t.Context()); err != nil {
					t.Fatal(err)
				}
				enterAdhocCheckedWork(t, f)
				terminal := f.request(t, "complete")
				call := f.adapter.Call
				f.adapter.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
					if _, err := call(ctx, method, raw); err != nil {
						return nil, err
					}
					return nil, errors.New("lost committed terminal acknowledgment")
				}
				if _, err := f.adapter.Execute(t.Context(), terminal); err == nil {
					t.Fatal("fault did not drop terminal acknowledgment")
				}
				f.adapter.Call = call
				if err := f.host.Fence(t.Context(), f.adapter.Grant); err == nil {
					t.Fatal("uncertain issued terminal allowed hard retirement")
				}
				if _, err := f.adapter.Execute(t.Context(), f.request(t, "release")); err == nil {
					t.Fatal("uncertain terminal operation permitted release")
				}
				if _, err := f.adapter.Inspect(t.Context(), terminal); err != nil {
					t.Fatal(err)
				}
			}
			before := f.count(t, "adhoc_effect_consumptions")
			if _, err := f.adapter.Inspect(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			if f.count(t, "adhoc_effect_consumptions") != before {
				t.Fatal("recovery re-ran a report")
			}
			if err := f.adapter.UnlockTask(t.Context(), f.task, "fixture-actor"); err != nil {
				t.Fatal(err)
			}
			if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
				t.Fatal(err)
			}
			if _, err := f.adapter.Execute(t.Context(), f.request(t, "release")); err != nil {
				t.Fatal(err)
			}
			if f.count(t, "adhoc_task_guards") != 0 {
				t.Fatal("recovery did not release exact reservation")
			}
		})
	}
}
func TestAdhocUnavailableAndStaleGenerationKeepGuard(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	original := f.adapter.Call
	f.adapter.Call = func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("fixture plugin unavailable")
	}
	p := f.request(t, "release")
	if _, err := f.adapter.Execute(t.Context(), p); err == nil {
		t.Fatal("missing plugin accepted release")
	}
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("unavailable plugin lost guard")
	}
	f.adapter.Call = original
	// The pending operation may be delivered later; changing its private reference
	// cannot turn a stale generation into recovery authority.
	changed := p
	changed.Operation.LeaseGeneration = "stale-generation"
	raw, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.registry.HandleRequest(t.Context(), "stale", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocRelease, raw); err == nil {
		t.Fatal("stale generation released guard")
	}
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("stale release erased guard")
	}
}
func TestAdhocStaleGenerationCannotReserve(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	p := f.request(t, "reserve")
	if err := f.host.RecordIntent(t.Context(), f.adapter.Grant, taskcoord.Operation(p), adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.registry.HandleRequest(t.Context(), "stale", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocReserve, raw); err == nil {
		t.Fatal("retired generation reserved task")
	}
	if f.count(t, "adhoc_task_guards") != 0 {
		t.Fatal("stale reservation wrote guard")
	}
}

// Two independent processes race the same stores; SQLite writer ordering is the
// authority, not a parent-process mutex. Results describe admission, not a stub.
func TestAdhocCoordinationProcessHelper(t *testing.T) {
	role := os.Getenv("WEFT_COORD_HELPER_ROLE")
	if role == "" {
		t.Skip("subprocess entry only")
	}
	if role != "pool" && role != "adhoc" && role != "fence" {
		t.Fatal("unknown helper role")
	}
	root := os.Getenv("WEFT_COORD_HELPER_ROOT")
	inputs := copyCoordInputs(t, runtimepath.Capture())
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	}()
	write := func(name string, data []byte) error {
		file, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return errors.Join(err, file.Close())
	}
	file, err := dir.Open("request.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(file)
	err = errors.Join(err, file.Close())
	if err != nil {
		t.Fatal(err)
	}
	p, err := daemonproto.DecodeAdhocEffectRequest(daemonproto.MethodTaskAdhocReserve, raw)
	if err != nil {
		t.Fatal(err)
	}
	store, err := storeinit.OpenSQLite(filepath.Join(root, ".weft", "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	if role != "fence" && os.Getenv("WEFT_COORD_RACE_PIPES") == "1" {
		ready := os.NewFile(3, "coord-ready")
		start := os.NewFile(4, "coord-start")
		if ready == nil || start == nil {
			t.Fatal("missing inherited race descriptors")
		}
		defer func() {
			if err := start.Close(); err != nil {
				t.Error(err)
			}
		}()
		_, readyErr := ready.Write([]byte{'R'})
		if err := errors.Join(readyErr, ready.Close()); err != nil {
			t.Fatal(err)
		}
		type receipt struct {
			b   byte
			err error
		}
		received := make(chan receipt, 1)
		go func() {
			var token [1]byte
			_, err := io.ReadFull(start, token[:])
			received <- receipt{token[0], err}
		}()
		select {
		case token := <-received:
			if token.err != nil || token.b != 'S' {
				t.Fatalf("race start receipt: token=%q err=%v", token.b, token.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("barrier timeout")
		}
	} else {
		if err := write("ready-"+role, []byte("ready")); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := dir.Stat("start"); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("barrier timeout")
			}
			time.Sleep(time.Millisecond)
		}
	}
	if role == "fence" {
		layout, err := inputs.Layout()
		if err != nil {
			t.Fatal(err)
		}
		authorityConfig, err := admissionstore.New(filepath.Join(root, ".weft", "daemon.db")).AdhocConfig(t.Context(), layout, inputs)
		if err != nil {
			t.Fatal(err)
		}
		host, err := adhoclease.Open(t.Context(), authorityConfig)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := host.Close(); err != nil {
				t.Error(err)
			}
		}()
		grant, _, err := host.RecoverTaskEffect(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		if err := host.Fence(t.Context(), grant); err != nil {
			t.Fatal(err)
		}
		if err := write("result-fence", []byte("fenced")); err != nil {
			t.Fatal(err)
		}
		return
	}
	admitted := false
	if role == "pool" {
		s := store.(*sqlite.SQLiteStore)
		l := sqlite.NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "fixture-pool", root, []string{"codex", "engine"})
		lease, err := l.LeaseTask(t.Context())
		if err != nil && !errors.Is(err, sqlite.ErrQueueEmpty) {
			t.Fatal(err)
		}
		admitted = lease != nil
	} else {
		plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root), weftlocal.WithRuntimeInputs(inputs))
		if err != nil {
			t.Fatal(err)
		}
		registry := NewRegistry()
		issuer, err := daemonproto.DecodeAdhocIssuerBootstrap(json.RawMessage(os.Getenv(daemonproto.AdhocReferenceBootstrapEnv)))
		if err != nil {
			t.Fatal(err)
		}
		registerTaskAdhocHandlers(t, registry, plugin, issuer, nil)
		response, err := registry.HandleRequest(t.Context(), "race", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocReserve, raw)
		if err != nil {
			t.Fatal(err)
		}
		result, err := daemonproto.DecodeAdhocEffectResult(response, p)
		receipt := result.Receipt
		if err != nil {
			t.Fatal(err)
		}
		admitted = receipt.Phase == "reserved"
	}
	value := "refused"
	if admitted {
		value = "admitted"
	}
	if err := write("result-"+role, []byte(value)); err != nil {
		t.Fatal(err)
	}
}
func TestAdhocPoolReservationCrossProcessRace(t *testing.T) {
	t.Parallel()
	for iteration := 0; iteration < 6; iteration++ {
		t.Run(string(rune('a'+iteration)), func(t *testing.T) {
			f := newCoordFixture(t)
			f.enqueue(t)
			p := f.request(t, "reserve")
			p = f.issue(t, p)
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.root, "request.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			var commands []*exec.Cmd
			var outputs []*bytes.Buffer
			var readers, starts []*os.File
			defer func() {
				for _, cmd := range commands {
					if cmd.ProcessState == nil {
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
					}
				}
			}()
			started := time.Now()
			for _, role := range []string{"pool", "adhoc"} {
				readyRead, readyWrite := coordPipe(t)
				startRead, startWrite := coordPipe(t)
				readers = append(readers, readyRead)
				starts = append(starts, startWrite)
				cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestAdhocCoordinationProcessHelper$", "-test.v")
				cmd.ExtraFiles = []*os.File{readyWrite, startRead}
				output := &bytes.Buffer{}
				cmd.Stdout = output
				cmd.Stderr = output
				outputs = append(outputs, output)
				bootstrap, err := json.Marshal(f.adapter.Bootstrap)
				if err != nil {
					t.Fatal(err)
				}
				cmd.Env = append(f.environ(t), "WEFT_COORD_HELPER_ROLE="+role, "WEFT_COORD_HELPER_ROOT="+f.root, "WEFT_COORD_RACE_PIPES=1", daemonproto.AdhocReferenceBootstrapEnv+"="+string(bootstrap))
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				commands = append(commands, cmd)
				if err := errors.Join(readyWrite.Close(), startRead.Close()); err != nil {
					t.Fatal(err)
				}
			}
			deadline := time.Now().Add(10 * time.Second)
			readyCount := 0
			release := func() {
				if readyCount != len(commands) {
					t.Fatalf("released admission before both helpers were ready: %d of %d", readyCount, len(commands))
				}
				for _, start := range starts {
					_, err := start.Write([]byte{'S'})
					if err = errors.Join(err, start.Close()); err != nil {
						t.Fatalf("release both ready helpers: %v", err)
					}
				}
			}
			for index, reader := range readers {
				requireCoordPipeByte(t, reader, 'R', deadline)
				readyCount++
				t.Logf("race role %d ready elapsed=%s", index, time.Since(started))
			}
			release()
			for index, cmd := range commands {
				if err := cmd.Wait(); err != nil {
					t.Fatalf("helper failed: %v\n%s", err, outputs[index].String())
				}
			}
			t.Logf("race roles joined elapsed=%s", time.Since(started))
			winners := 0
			for _, role := range []string{"pool", "adhoc"} {
				data, err := os.ReadFile(filepath.Join(f.root, "result-"+role))
				if err != nil {
					t.Fatal(err)
				}
				if strings.TrimSpace(string(data)) == "admitted" {
					winners++
				}
			}
			if winners != 1 {
				t.Fatalf("exclusive task admissions=%d want exactly one", winners)
			}
			for _, name := range []string{"ready-pool", "ready-adhoc", "start"} {
				if _, err := os.Stat(filepath.Join(f.root, name)); !os.IsNotExist(err) {
					t.Fatalf("race role used filesystem rendezvous %s: %v", name, err)
				}
			}
		})
	}
}

func coordPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
	return reader, writer
}

func requireCoordPipeByte(t *testing.T, reader *os.File, want byte, deadline time.Time) {
	t.Helper()
	if err := reader.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var token [1]byte
	if _, err := io.ReadFull(reader, token[:]); err != nil || token[0] != want {
		t.Fatalf("race rendezvous %s: token=%q want=%q err=%v", reader.Name(), token[0], want, err)
	}
}

type coordCommitBarrier struct {
	storage.Store
	request          daemonproto.AdhocEffectParams
	entered, proceed chan struct{}
	once             sync.Once
}

func (b *coordCommitBarrier) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return b.Store.WithTx(ctx, func(tx storage.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		if phase, err := sqlite.RequireAdhocReferenceGuard(ctx, tx, b.request); err == nil && phase == "reserved" {
			b.once.Do(func() { close(b.entered) })
			select {
			case <-b.proceed:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
}
func TestAdhocCoreGateHeldThroughPluginCommit(t *testing.T) {
	t.Parallel()
	testAdhocCoreGateHeldThroughPluginCommit(t)
}
func testAdhocCoreGateHeldThroughPluginCommit(t *testing.T) {
	t.Helper()
	f := newCoordFixture(t)
	p := f.issue(t, f.request(t, "reserve"))
	barrier := &coordCommitBarrier{Store: f.store, request: p, entered: make(chan struct{}), proceed: make(chan struct{})}
	plugin, err := weftlocal.New("", weftlocal.WithStore(barrier), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.runtimeInputs(t)))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	registerTaskAdhocHandlers(t, registry, plugin, f.adapter.Bootstrap, nil)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, e := registry.HandleRequest(ctx, "commit", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocReserve, raw)
		result <- e
	}()
	select {
	case <-barrier.entered:
	case <-ctx.Done():
		t.Fatal("no positive task transaction control")
	}
	// Soft loss is independent of provider I/O; hard retirement must return a
	// recovery-required refusal until the native transaction's outcome is known.
	if err := f.host.Fence(ctx, f.adapter.Grant); err == nil {
		close(barrier.proceed)
		t.Fatal("hard retirement overtook possible commit")
	}
	close(barrier.proceed)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if f.count(t, "adhoc_task_guards") != 1 || f.count(t, "adhoc_effect_consumptions") != 1 {
		t.Fatal("admitted transaction did not commit exactly once")
	}
	if err := f.host.Fence(ctx, f.adapter.Grant); err == nil {
		t.Fatal("lost reply was treated as receipt")
	}
	if _, err := f.adapter.Inspect(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(ctx, f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
}
func TestAdhocReferenceFenceWaitsForProviderCommit(t *testing.T) {
	t.Parallel()
	testAdhocCoreGateHeldThroughPluginCommit(t)
}
func TestAdhocChangedDigestCannotApplyOrRelease(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	p := f.request(t, "progress")
	p = f.issue(t, p)
	changed := p
	changed.Operation.Command = json.RawMessage(`{"message":"forged effect"}`)
	raw, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	before := f.count(t, "adhoc_effect_consumptions")
	if _, err := f.registry.HandleRequest(t.Context(), "changed", hostproto.ComponentDaemon, daemonproto.MethodTaskAdhocApply, raw); err == nil {
		t.Fatal("changed command digest committed")
	}
	if f.count(t, "adhoc_effect_consumptions") != before {
		t.Fatal("changed command wrote receipt")
	}
}

func TestAdhocExpiryAndUnknownProcessCannotReleaseGuard(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	observer := f.host.NewProcessObserver(f.adapter.Grant)
	ctx := executor.WithLeaseBinding(t.Context(), f.adapter.Grant.Binding())
	if err := observer.BeforeStart(ctx, "unknown-launch-gap"); err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rawDB.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := rawDB.Exec(`UPDATE adhoc_grants SET expires_at=? WHERE lease_token=?`, timefmt.Format(time.Now().Add(-time.Hour).UTC()), f.adapter.Grant.Run.Lease.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Execute(t.Context(), f.request(t, "release")); err == nil {
		t.Fatal("expiry alone released guard")
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Execute(t.Context(), f.request(t, "release")); err == nil {
		t.Fatal("unknown launch gap treated as engine drainage")
	}
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("unknown process lost task protection")
	}
}

func TestAdhocReporterRejectsUndeclaredWorkflowEdge(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	local := f.host.NewReporter(f.adapter.Grant, nil)
	reporter, err := taskcoord.NewReporter(f.adapter, local)
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), f.adapter.Grant.Binding())
	if err := reporter.EnterWorkflowState(ctx, f.adapter.Grant.Run.Lease.Token, "claimed", "todo"); err == nil || !strings.Contains(err.Error(), `undeclared workflow edge "claimed" -> "todo": invalid`) {
		t.Fatalf("undeclared edge validator not reached: %v", err)
	}
	row, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "claimed" {
		t.Fatalf("invalid edge mutated task: %+v", row)
	}
}

func TestAdhocCompletionRequiresCheckedWork(t *testing.T) {
	t.Parallel()
	f := newCoordCheckedWorkFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	removeDispatchEntryEvidence(t, f.store, f.task)
	before, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	refused, err := f.adapter.Execute(t.Context(), f.request(t, "complete"))
	want := "task " + f.task + " must move to in_progress (or the workflow's work state) after claiming before completing"
	if err == nil || err.Error() != want || refused.Phase != "refused" || refused.Refusal != want {
		t.Fatalf("unchecked ad hoc completion: phase=%q refusal=%q err=%v", refused.Phase, refused.Refusal, err)
	}
	after, err := f.store.GetTask(t.Context(), f.task)
	if err != nil || after.Status != before.Status || after.LockedBy != before.LockedBy ||
		after.ClaimedBy != before.ClaimedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("refused ad hoc completion changed task: before=%+v after=%+v err=%v", before, after, err)
	}
	// The host finalizes a refused terminal attempt. Use a fresh acquisition
	// to verify the admitted path while preserving terminal fencing.
	f = newCoordCheckedWorkFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	enterAdhocCheckedWork(t, f)
	completed, err := f.adapter.Execute(t.Context(), f.request(t, "complete"))
	if err != nil || completed.Phase != "closing" {
		t.Fatalf("checked ad hoc completion: phase=%q err=%v", completed.Phase, err)
	}
	after, err = f.store.GetTask(t.Context(), f.task)
	if err != nil || after.Status != model.TaskStatusCompleted || after.CompletedAt == nil {
		t.Fatalf("completion did not commit: %+v err=%v", after, err)
	}
}

func enterAdhocCheckedWork(t *testing.T, f *coordFixture) {
	t.Helper()
	command := service.AdhocTaskCommand{From: "claimed", State: "in_progress"}
	request, err := f.adapter.Request("state", command)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Execute(t.Context(), request); err != nil {
		t.Fatalf("ad hoc checked work entry: %v", err)
	}
}

// Simulate historical loss of admission evidence while retaining the real
// acquisition and lock, so the negative control reaches the terminal writer.
func removeDispatchEntryEvidence(t *testing.T, store *sqlite.SQLiteStore, taskID string) {
	t.Helper()
	result, err := store.DB().ExecContext(t.Context(), `DELETE FROM task_status_log
		WHERE task_id=? AND json_extract(action_audit, '$.run_entry') IS NOT NULL`, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := result.RowsAffected(); count != 1 || err != nil {
		t.Fatalf("remove dispatch admission evidence: count=%d err=%v", count, err)
	}
}

func TestDispatchPlacementsRecordMatchingReleaseEvidence(t *testing.T) {
	f := newCoordFixture(t)
	ctx := t.Context()
	svc := newRootTaskService(f.store, f.root)
	task, err := f.store.GetTask(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	release, err := f.store.CreateRelease(ctx, model.CreateRelease{ProjectID: task.ProjectID, Name: "Placement parity", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateData(ctx, f.task, service.TaskDataUpdate{ExpectedUpdatedAt: &task.UpdatedAt,
		Fields: service.TaskDataFields{ReleaseID: &release.ID}, ReleaseAddition: fixtureReleaseAdditionPair()}); err != nil {
		t.Fatal(err)
	}

	f.reserve(t)
	if err := f.adapter.Activate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Execute(ctx, f.request(t, "complete")); err != nil {
		t.Fatal(err)
	}
	if err := f.adapter.UnlockTask(ctx, f.task, f.adapter.Binding.ActorID); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(ctx, f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Execute(ctx, f.request(t, "release")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: model.TaskStatusTodo}); err != nil {
		t.Fatal(err)
	}

	f.enqueue(t)
	backend := newEscalateCrashBackend(t, f.store, f.root, false)
	var lease daemonproto.WorkerLeaseResult
	if err := json.Unmarshal(redispatchRaceMustCall(t, backend.handleLease, daemonproto.WorkerLeaseParams{
		RunContractVersion: hostproto.RunContractVersion, ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t),
	}), &lease); err != nil {
		t.Fatal(err)
	}
	binding := redispatchRaceBinding(lease)
	lock := hostproto.LockParams{WorkerExecutionBinding: binding, TaskID: f.task, LockerID: backend.ownerID()}
	redispatchRaceMustCall(t, backend.handleExecutionLock, lock)
	redispatchRaceMustCall(t, backend.handleExecutionLock, lock)
	redispatchRaceMustCall(t, backend.handleComplete, daemonproto.WorkerCompleteParams{
		WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true},
	})

	history, err := f.store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: f.task})
	if err != nil {
		t.Fatal(err)
	}
	var pool, adhoc *model.StatusTransition
	for i := range history {
		row := &history[i]
		if row.ActionAudit == nil || row.ActionAudit.RunEntry == "" {
			continue
		}
		switch {
		case strings.HasPrefix(row.ActionAudit.RunEntry, "pool:") && pool == nil:
			pool = row
		case strings.HasPrefix(row.ActionAudit.RunEntry, "adhoc:") && adhoc == nil:
			adhoc = row
		default:
			t.Fatalf("duplicate or unexpected admission evidence: %+v", row)
		}
	}
	if pool == nil || adhoc == nil || pool.ActionAudit.ReleaseCheck == nil || adhoc.ActionAudit.ReleaseCheck == nil {
		t.Fatalf("missing placement evidence: pool=%+v ad hoc=%+v", pool, adhoc)
	}
	if *pool.ActionAudit.ReleaseCheck != *adhoc.ActionAudit.ReleaseCheck ||
		pool.ActionAudit.Event != "release_checked_work" || adhoc.ActionAudit.Event != pool.ActionAudit.Event ||
		pool.ActionAudit.ReleaseCheck.ReleaseID != release.ID ||
		pool.ActionAudit.ReleaseCheck.Outcome != "passed" || pool.ActionAudit.ReleaseCheck.Status != "in_progress" ||
		pool.FromStatus != pool.ToStatus || adhoc.FromStatus != adhoc.ToStatus {
		t.Fatalf("placement release evidence differs: pool=%+v ad hoc=%+v", pool.ActionAudit, adhoc.ActionAudit)
	}
}
