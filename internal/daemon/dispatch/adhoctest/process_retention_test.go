//go:build darwin || linux

package adhoctest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
)

// The next census acknowledges the prior sample's application. EOF is released
// only after capture, optional complete absence, and replacement have been seen.
type releaseCensusProbe struct {
	mu      sync.Mutex
	leader  execproc.ProcessIdentity
	samples int
	absence bool
	end     *io.PipeWriter
}

type publicationDrainProbe struct{}

func (publicationDrainProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, nil
}
func (publicationDrainProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, errors.New("untrusted census 429 overloaded fixture")
}

// The publication-shaped failure uses the real plain Codex adapter, successful
// committed work, the durable host observer, and the original release guard.
func TestAdhocProcessObservationPreservesCauseAndReleaseHold(t *testing.T) {
	gates := &BaselineGates{}
	deps, _, policy := Ranged(t, BaselineWorkflow, gates)
	binary := filepath.Join(t.TempDir(), "codex")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nset -eu\ncat >/dev/null\nprintf 'committed result' > result.txt\ngit add result.txt\ngit commit -qm fixture\nprintf 'untrusted child stderr' >&2\necho 'fixture success'\n")
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", codex.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	deps.Adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	ctx := execproc.WithProcessIdentityProbe(t.Context(), publicationDrainProbe{})
	out, err := dispatch.NewService(deps).Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}})
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) || !errors.Is(err, adhoclease.ErrConflict) || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
		t.Fatalf("cause/hold/outcome lost: %+v %v", out.Observation, err)
	}
	if strings.Contains(err.Error(), "untrusted") || !strings.Contains(err.Error(), "PROCESS_DRAIN_UNCONFIRMED") {
		t.Fatalf("unsafe or missing rendered cause: %v", err)
	}
	found := false
	for _, receipt := range out.Observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			text := string(receipt.Event.Payload)
			found = strings.Contains(text, "PROCESS_DRAIN_UNCONFIRMED") && strings.Contains(text, "scope=observed_process_tree")
			if strings.Contains(text, "untrusted") {
				t.Fatal("untrusted terminal diagnostic", text)
			}
		}
	}
	if !found {
		t.Fatal("terminal outcome omitted process diagnostic")
	}
	db, openErr := sql.Open("sqlite", filepath.Join(policy.Root, ".weft", "daemon.db"))
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer func() { _ = db.Close() }()
	var phase, binding string
	var releases, terminals, executions int
	if err := db.QueryRow("SELECT phase FROM adhoc_execution_drains").Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT phase FROM adhoc_task_bindings").Scan(&binding); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM adhoc_operations WHERE kind='release'").Scan(&releases); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM adhoc_operations WHERE kind IN ('complete','fail','escalate')").Scan(&terminals); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM adhoc_execution_drains").Scan(&executions); err != nil {
		t.Fatal(err)
	}
	if phase != "unknown" || binding != "close_pending" || releases != 0 || terminals != 1 || executions != 1 || len(gates.calls) != 0 || slices.Contains(policy.Calls, "release") {
		t.Fatalf("release guard bypass: phase=%s binding=%s releases=%d terminals=%d calls=%v", phase, binding, releases, terminals, policy.Calls)
	}
	if out.Result == nil || out.Result.HeadCommit == "" {
		t.Fatal("committed partial result lost")
	}
	if Git(t, policy.Root, "rev-parse", out.Result.RefName) != out.Result.HeadCommit ||
		Git(t, policy.Root, "show", out.Result.HeadCommit+":result.txt") != "committed result" {
		t.Fatal("retained source branch does not contain the committed partial result")
	}
	retained := false
	for _, receipt := range out.Observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "workspace_disposition" {
			var payload struct {
				Workspace *executor.Workspace
				Value     string
			}
			if e := json.Unmarshal(receipt.Event.Payload, &payload); e != nil {
				t.Fatal(e)
			}
			if payload.Value == executor.WorktreeCleanupReady {
				t.Fatal("uncertain process authorized cleanup")
			}
			if payload.Value == executor.WorktreeInspectionOnly && payload.Workspace != nil {
				if _, e := os.Stat(payload.Workspace.RootDir); e != nil {
					t.Fatal("inspection workspace removed", e)
				}
				retained = true
			}
		}
	}
	if !retained {
		t.Fatal("inspection retention missing")
	}
}

func (p *releaseCensusProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leader = execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "leader"}
	return p.leader, nil
}

func (p *releaseCensusProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.samples++
	child := execproc.ProcessIdentity{PID: p.leader.PID + 1000000, ParentPID: p.leader.PID, Group: p.leader.PID + 1000000, Birth: "child"}
	switch p.samples {
	case 1:
		return []execproc.ProcessIdentity{p.leader, child}, nil
	case 2:
		if p.absence {
			return []execproc.ProcessIdentity{p.leader}, nil
		}
	case 4:
		_ = p.end.Close()
		return nil, nil
	default:
		if p.samples > 4 {
			return nil, nil
		}
	}
	child.ParentPID, child.Birth = 1, "replacement"
	return []execproc.ProcessIdentity{p.leader, child}, nil
}

type releaseCensusExecutor struct{ absence bool }

func (e releaseCensusExecutor) Execute(ctx context.Context, _ string, _ *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	r, w := io.Pipe()
	defer func() { _ = r.Close(); _ = w.Close() }()
	probe := &releaseCensusProbe{absence: e.absence, end: w}
	// Retain the production durable observer and captured lease binding; replace
	// only OS census input. The command exits only after sample four releases EOF.
	result := execproc.Run(execproc.WithProcessIdentityProbe(ctx, probe), execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "read finish; exit 0"}, Stdin: r, Timeout: 15 * time.Second, WaitDelay: time.Second})
	if result.Class == execproc.StartError || result.Class == execproc.Timeout {
		return nil, result.Err
	}
	// Both arms request the same legitimate terminal escalation. A confirmed
	// escalation cannot authorize release while its process drain is unknown.
	events := make(chan iexecutor.Event, 1)
	events <- iexecutor.EscalateEvent{Question: "fixture decision"}
	close(events)
	return events, nil
}

func TestAdhocReleaseConflictOrigin(t *testing.T) {
	for _, absence := range []bool{true, false} {
		t.Run(map[bool]string{true: "proven_absence_releases", false: "retained_mismatch_holds"}[absence], func(t *testing.T) {
			deps, _, policy := Ranged(t, BaselineWorkflow, &BaselineGates{})
			registry := iexecutor.NewExecutorRegistry()
			registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
				return releaseCensusExecutor{absence: absence}, nil
			})
			if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
				t.Fatal(err)
			}
			deps.Adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
			out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline"}})
			if out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
				t.Fatalf("fixture did not confirm escalation: observation=%+v err=%v", out.Observation, err)
			}
			db, openErr := sql.Open("sqlite", filepath.Join(policy.Root, ".weft", "daemon.db"))
			if openErr != nil {
				t.Fatal(openErr)
			}
			defer func() { _ = db.Close() }()
			var phase, binding string
			var raw []byte
			var releases, confirmed, holds int
			if e := db.QueryRow(`SELECT phase,drain_receipt FROM adhoc_execution_drains`).Scan(&phase, &raw); e != nil {
				t.Fatal(e)
			}
			if e := db.QueryRow(`SELECT phase FROM adhoc_task_bindings`).Scan(&binding); e != nil {
				t.Fatal(e)
			}
			if e := db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE kind='release'`).Scan(&releases); e != nil {
				t.Fatal(e)
			}
			if e := db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE kind='escalate' AND state='confirmed'`).Scan(&confirmed); e != nil {
				t.Fatal(e)
			}
			if e := db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE state IN ('pending','uncertain')`).Scan(&holds); e != nil {
				t.Fatal(e)
			}
			var evidence execproc.ProcessEvidence
			if e := json.Unmarshal(raw, &evidence); e != nil {
				t.Fatal(e)
			}
			if confirmed != 1 || holds != 0 || !evidence.Joined {
				t.Fatalf("other recovery hold: confirmed=%d operation_holds=%d evidence=%+v", confirmed, holds, evidence)
			}
			if absence {
				if errors.Is(err, adhoclease.ErrConflict) || phase != "drained" || binding != "closed" || releases != 1 || !slices.Contains(policy.Calls, "release") || !evidence.DrainKnown || len(evidence.Owned) != 1 {
					t.Errorf("false drain hold blocked deferred release: phase=%s binding=%s release_intents=%d calls=%v evidence=%+v err=%v", phase, binding, releases, policy.Calls, evidence, err)
				}
			} else if !errors.Is(err, adhoclease.ErrConflict) || phase != "unknown" || binding != "close_pending" || releases != 0 || slices.Contains(policy.Calls, "release") || evidence.DrainKnown || len(evidence.Owned) != 1 || !strings.Contains(evidence.Reason, "retained_birth_mismatch") {
				t.Errorf("unknown drain bypassed recoveryReady: phase=%s binding=%s release_intents=%d calls=%v evidence=%+v err=%v", phase, binding, releases, policy.Calls, evidence, err)
			}
			t.Logf("deferred release -> Adapter.Execute(Recovery) -> RecordIntent -> recoveryReady: absence=%v drain=%s binding=%s release_intents=%d operation_holds=%d conflict=%v reason=%q", absence, phase, binding, releases, holds, errors.Is(err, adhoclease.ErrConflict), evidence.Reason)
		})
	}
}
