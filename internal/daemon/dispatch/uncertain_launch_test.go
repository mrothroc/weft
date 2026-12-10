//go:build darwin || linux

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

type uncertainStdioProbe struct {
	ready <-chan struct{}
	cause error
	calls int
}

func (p *uncertainStdioProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	p.calls++
	select {
	case <-p.ready:
		return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, p.cause
	case <-ctx.Done():
		return execproc.ProcessIdentity{}, ctx.Err()
	}
}
func (*uncertainStdioProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, nil
}
func TestAdhocStdioUncertainLaunchInspection(t *testing.T) { testAdhocUncertainStdio(t, true) }
func TestAdhocStdioUncertainLaunchInspectionNoWorkflow(t *testing.T) {
	testAdhocUncertainStdio(t, false)
}
func testAdhocUncertainStdio(t *testing.T, workflow bool) {
	t.Helper()
	gates := &fullRangeBaselineGates{}
	var deps dispatch.Deps
	var root string
	var policy *rangeTaskPolicy
	if workflow {
		deps, _, policy = rangedFixture(t, fullRangeBaselineWorkflow, gates)
		root = policy.root
	} else {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		root, _, _, _, deps = adhocFixture(t, false)
	}
	ready, source := executortest.ReadinessTimeout(t)
	binary := filepath.Join(t.TempDir(), "engine")
	marker := filepath.Join(t.TempDir(), "effects")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf x >> '"+marker+"'\n"+ready)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", stdio.NewFactory())
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	deps.Adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	probe := &uncertainStdioProbe{ready: source(0), cause: context.Canceled}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ctx = execproc.WithProcessIdentityProbe(ctx, probe)
	input := adhocInput()
	if workflow {
		input = dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}}
	}
	out, err := dispatch.NewService(deps).Dispatch(ctx, input)
	select {
	case <-probe.ready:
	default:
		t.Fatalf("fixture engine exited before signaling readiness: %v", err)
	}
	var observation *execproc.ProcessObservationError
	var handled *executor.HandledRunError
	var failure *executor.ExecutionFailureError
	if !errors.As(err, &observation) || !errors.As(err, &handled) || !errors.As(err, &failure) || !errors.Is(err, probe.cause) {
		t.Errorf("inspection typed causes lost: %v", err)
	}
	want := executor.TerminalReportFail
	if workflow {
		want = executor.TerminalReportEscalate
	}
	if out.Observation == nil {
		t.Fatal("missing run observation", err)
	}
	if !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != want {
		t.Errorf("terminal=%+v want=%s err=%v", out.Observation.Terminal, want, err)
	}
	terminals, inspection := 0, false
	for _, r := range out.Observation.Events {
		if r.Event == nil {
			continue
		}
		switch r.Event.Kind {
		case "terminal_outcome":
			terminals++
			if !strings.Contains(string(r.Event.Payload), "scope=observed_process_tree") {
				t.Errorf("missing trusted diagnostic: %s", r.Event.Payload)
			}
		case "gate_evaluation", "artifact_publication":
			t.Errorf("dependent effect after uncertain launch: %s", r.Event.Kind)
		case "workspace_disposition":
			var p struct {
				Workspace *executor.Workspace
				Value     string
			}
			if e := json.Unmarshal(r.Event.Payload, &p); e != nil {
				t.Fatal(e)
			}
			if p.Value == executor.WorktreeCleanupReady {
				t.Error("uncertain launch authorized cleanup")
			}
			if p.Value == executor.WorktreeInspectionOnly && p.Workspace != nil {
				inspection = true
				if _, e := os.Stat(p.Workspace.RootDir); e != nil {
					t.Error("inspection tree removed", e)
				}
			}
		}
	}
	if terminals != 1 || !inspection {
		t.Errorf("terminal count=%d inspection=%v", terminals, inspection)
	}
	data, e := os.ReadFile(marker)
	if e != nil || string(data) != "x" || probe.calls != 1 || len(gates.calls) != 0 {
		t.Errorf("execution count: marker=%q capture=%d gates=%v err=%v", data, probe.calls, gates.calls, e)
	}
	db, e := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	var phase string
	var raw []byte
	var executions int
	if e = db.QueryRow("SELECT phase,drain_receipt FROM adhoc_execution_drains").Scan(&phase, &raw); e != nil {
		t.Fatal(e)
	}
	if e = db.QueryRow("SELECT count(*) FROM adhoc_execution_drains").Scan(&executions); e != nil {
		t.Fatal(e)
	}
	var evidence execproc.ProcessEvidence
	if e = json.Unmarshal(raw, &evidence); e != nil {
		t.Fatal(e)
	}
	if phase != "unknown" || executions != 1 || !evidence.Joined || evidence.DrainKnown || evidence.NotStarted {
		t.Errorf("drain proof: phase=%s count=%d evidence=%+v", phase, executions, evidence)
	}
	if workflow {
		var binding string
		var releases, physical int
		if e = db.QueryRow("SELECT phase FROM adhoc_task_bindings").Scan(&binding); e != nil {
			t.Fatal(e)
		}
		if e = db.QueryRow("SELECT count(*) FROM adhoc_operations WHERE kind='release'").Scan(&releases); e != nil {
			t.Fatal(e)
		}
		if e = db.QueryRow("SELECT count(*) FROM adhoc_operations WHERE kind IN ('complete','fail','escalate') AND state='confirmed'").Scan(&physical); e != nil {
			t.Fatal(e)
		}
		if binding != "close_pending" || releases != 0 || physical != 1 || !errors.Is(err, adhoclease.ErrConflict) {
			t.Errorf("release/terminal hold: binding=%s releases=%d physical=%d err=%v", binding, releases, physical, err)
		}
	}
}
