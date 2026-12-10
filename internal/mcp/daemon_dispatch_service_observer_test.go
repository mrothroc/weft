package mcp_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type ingressObserver struct {
	executor.EventSink
	count *atomic.Int64
}

func (s *ingressObserver) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	r, err := s.EventSink.Deliver(ctx, e)
	s.count.Add(1)
	return r, err
}

// logDispatchProcessFailure keeps process diagnostics visible without replacing
// the dispatch error. Full drain evidence lives in the durable receipt, not in
// ProcessObservationError; its Reason includes census outage and issue counts.
func logDispatchProcessFailure(t *testing.T, root, runID string, dispatchErr error) {
	t.Helper()
	var observation *execproc.ProcessObservationError
	if errors.As(dispatchErr, &observation) {
		initial, err := json.Marshal(observation.InitialSample)
		if err != nil {
			t.Logf("marshal initial process sample: %v", err)
		}
		t.Logf("process observation reason=%s detail=%v initial_sample=%s", observation.Reason, observation.Err, initial)
	} else {
		t.Log("dispatch error has no typed ProcessObservationError")
	}
	resolved, resolveErr := adhocstate.Resolve(t.Context(), runtimepath.Capture(), root)
	if resolveErr != nil {
		t.Logf("resolve run-state store: %v", resolveErr)
		return
	}
	db, err := sql.Open("sqlite", sqliteuri.File(filepath.Join(resolved.StoreRoot, ".weft", "daemon.db"), "mode=ro"))
	if err != nil {
		t.Logf("open process evidence: %v", err)
		return
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), `SELECT d.drain_receipt FROM adhoc_execution_drains d JOIN adhoc_grants g ON g.lease_token=d.lease_token WHERE g.run_id=? ORDER BY d.execution_id`, runID)
	if err != nil {
		t.Logf("read process evidence for run %s: %v", runID, err)
		return
	}
	defer func() { _ = rows.Close() }()
	count := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Logf("scan process evidence: %v", err)
			continue
		}
		var evidence execproc.ProcessEvidence
		if err := json.Unmarshal(raw, &evidence); err != nil {
			t.Logf("decode process evidence: %v; receipt=%s", err, raw)
			continue
		}
		count++
		t.Logf("process evidence drain_known=%t owned_count=%d reason=%s receipt=%s", evidence.DrainKnown, len(evidence.Owned), evidence.Reason, raw)
	}
	if err := rows.Err(); err != nil {
		t.Logf("iterate process evidence: %v", err)
	}
	if count == 0 {
		t.Logf("no decoded process evidence for run %s", runID)
	}
}

func TestForegroundDispatchObserverIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
	root, a, engine := managedAdhocFixture(t)
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: a})
	method := reflect.ValueOf(tool).MethodByName("ForegroundDispatchService")
	if !method.IsValid() {
		t.Fatal("daemon composition offers only rendered MCP dispatch, not typed foreground access")
	}
	counts := make([]atomic.Int64, 2)
	services := make([]*dispatch.Service, 2)
	for i := range services {
		wrap := func(base executor.EventSink) executor.EventSink {
			return &ingressObserver{EventSink: base, count: &counts[i]}
		}
		services[i] = method.Call([]reflect.Value{reflect.ValueOf(wrap)})[0].Interface().(*dispatch.Service)
	}
	for i, svc := range services {
		out, err := svc.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture", Executor: "fixture"}})
		if err != nil {
			logDispatchProcessFailure(t, root, out.RunID, err)
		}
		if err != nil || out.Result == nil {
			t.Fatalf("typed foreground run %d: %+v %v", i, out, err)
		}
		if counts[i].Load() == 0 {
			t.Fatalf("observer %d absent", i)
		}
		if i == 0 && counts[1].Load() != 0 {
			t.Fatal("second observer leaked into first invocation")
		}
	}
	if engine.calls != 2 {
		t.Fatalf("real engine calls=%d", engine.calls)
	}
	if !reflect.ValueOf(a).Elem().FieldByName("WrapSink").IsNil() {
		t.Fatal("foreground accessor mutated shared ad hoc dependencies")
	}
}

func TestForegroundDispatchPreservesConfiguredObserver(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
	root, a, _ := managedAdhocFixture(t)
	// Composition needs only deterministic completion events, not a subprocess.
	registry, _ := adhocProbeRegistry(t)
	a.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	var configured, foreground atomic.Int64
	field := reflect.ValueOf(a).Elem().FieldByName("WrapSink")
	if !field.IsValid() {
		t.Fatal("dispatch composition lacks the configured observer hook")
	}
	field.Set(reflect.ValueOf(func(base executor.EventSink) executor.EventSink {
		return &ingressObserver{EventSink: base, count: &configured}
	}))
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: a})
	method := reflect.ValueOf(tool).MethodByName("ForegroundDispatchService")
	if !method.IsValid() {
		t.Fatal("daemon composition lacks typed foreground access")
	}
	wrap := func(base executor.EventSink) executor.EventSink {
		return &ingressObserver{EventSink: base, count: &foreground}
	}
	svc := method.Call([]reflect.Value{reflect.ValueOf(wrap)})[0].Interface().(*dispatch.Service)
	_, err := svc.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture", Executor: "fixture-engine"}})
	if err != nil {
		t.Fatal(err)
	}
	if configured.Load() == 0 || configured.Load() != foreground.Load() {
		t.Fatalf("configured observer lost: configured=%d foreground=%d", configured.Load(), foreground.Load())
	}
}
