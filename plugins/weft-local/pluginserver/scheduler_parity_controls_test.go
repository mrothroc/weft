//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Keep the recorder genuinely absent while retaining required workflow reporting.
type schedulerSourceWithoutAudit struct {
	executor.TaskSource
	executor.WorkflowStateReporter
}
type schedulerRetainedWorkspace struct {
	root, marker string
	cleaned      int
}

func (p *schedulerRetainedWorkspace) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root}, nil
}
func (p *schedulerRetainedWorkspace) Cleanup(context.Context, *executor.Workspace) error {
	p.cleaned++
	return os.Remove(p.marker)
}

func TestSchedulerProducer_AuditMaterialPreservation(t *testing.T) {
	for _, mode := range []string{"missing_recorder", "refused_recorder", "lost_ack"} {
		t.Run(mode, func(t *testing.T) {
			f, b, lease := schedulerParityLease(t)
			workspace := t.TempDir()
			marker := filepath.Join(workspace, "retained-evidence.json")
			material := []byte(`{"review":"preserve exact material","artifact":"opaque-result"}`)
			if e := os.WriteFile(marker, material, 0600); e != nil {
				t.Fatal(e)
			}
			cp := executor.GateCheckpoint{CommandID: "audit-material", TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: workspace, StageOutput: json.RawMessage(material), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour)}
			stored := sqlite.NewSQLiteCheckpointStore(f.store.DB())
			if e := stored.SaveCheckpoint(t.Context(), cp); e != nil {
				t.Fatal(e)
			}
			before, e := stored.LoadCheckpoint(t.Context(), lease.TaskID)
			if e != nil {
				t.Fatal(e)
			}
			var source executor.TaskSource = b
			if mode == "missing_recorder" {
				source = schedulerSourceWithoutAudit{TaskSource: b, WorkflowStateReporter: b}
			} else {
				b.audit = func(_ context.Context, _ executor.GateEvaluationRecord, next func() error) error {
					if mode == "lost_ack" {
						if e := next(); e != nil {
							return e
						}
					}
					return errors.New("audit acknowledgement refused")
				}
			}
			engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'retained engine output'\n")
			factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
			provisioner := &schedulerRetainedWorkspace{root: workspace, marker: marker}
			gates := &schedulerParityGates{}
			wf := worker.NewWorkflowRunner(source, factory, provisioner, gates)
			wf.SetCheckpointStore(sqlite.NewLeaseCheckpointStore(b.b.snapshotBinding().leaser))
			runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: source, EngineFactory: factory, Provisioner: provisioner, Workflow: wf, Checkpoints: sqlite.NewLeaseCheckpointStore(b.b.snapshotBinding().leaser), Locker: b, LockerID: "host-worker"})
			_, e = schedulerRunLease(t.Context(), runner, b, lease)
			var recovery *executor.GateEvaluationRecoveryError
			if !errors.As(e, &recovery) {
				t.Fatalf("missing typed audit recovery: %T %v", e, e)
			}
			after, e := stored.LoadCheckpoint(t.Context(), lease.TaskID)
			if e != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("audit failure changed durable material: before=%+v after=%+v err=%v", before, after, e)
			}
			data, e := os.ReadFile(marker)
			if e != nil || string(data) != string(material) || provisioner.cleaned != 0 {
				t.Fatalf("audit recovery erased workspace: cleanups=%d bytes=%s error=%v", provisioner.cleaned, data, e)
			}
			record.mu.Lock()
			attempts := len(record.quests)
			record.mu.Unlock()
			b.mu.Lock()
			order := append([]string(nil), b.order...)
			b.mu.Unlock()
			if attempts != 1 || !reflect.DeepEqual(order, []string{"ack", "engine"}) {
				t.Fatalf("audit failure continued execution/reporting: attempts=%d order=%v", attempts, order)
			}
			var feedback int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&feedback); e != nil || feedback != 0 {
				t.Fatalf("audit failure fabricated terminal feedback: %d %v", feedback, e)
			}
			t.Logf("PARITY_AFTER_CONTROL mode=%s attempts=%d checkpoint_preserved=true material=%q cleanup=%d reports=%d order=%v", mode, attempts, data, provisioner.cleaned, feedback, order)
		})
	}
}

func TestSchedulerProducer_NativeSpecControls(t *testing.T) {
	for _, tc := range []struct {
		name, spec string
		valid      bool
	}{
		{"empty_object", "{}", true}, {"null", "null", true},
		{"empty", "", false}, {"malformed", "{", false}, {"text", "opaque plain text", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, b, lease := schedulerParityLease(t)
			var original []byte
			if e := f.store.DB().QueryRow("SELECT task_spec FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&original); e != nil {
				t.Fatal(e)
			}
			lease.TaskSpec = []byte(tc.spec)
			engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'previous engine output'\n")
			if tc.valid {
				_, e := schedulerRunLease(t.Context(), schedulerExecutionRunner(t, b, engine, &schedulerParityGates{}, f.store.WorkflowProjectRoot()), b, lease)
				if e != nil {
					t.Fatal(e)
				}
				record.mu.Lock()
				defer record.mu.Unlock()
				if len(record.quests) != 2 {
					t.Fatalf("valid spec did not revise exactly once: %d", len(record.quests))
				}
				var next iexecutor.Quest
				if e = json.Unmarshal(record.quests[1], &next); e != nil {
					t.Fatal(e)
				}
				if next.Revision == nil || next.Revision.PriorOutputSummary != "previous engine output" || len(next.Revision.Findings) != 1 || next.Revision.Findings[0].Message != "preserve the exact rejected finding" {
					t.Fatalf("valid normalization lost feedback: %+v", next)
				}
				if !strings.Contains(record.prompts[1], "BEGIN REVIEW DATA") || !strings.Contains(record.prompts[1], "previous engine output") {
					t.Fatalf("actual rendered prompt lost revision: %s", record.prompts[1])
				}
				t.Logf("PARITY_SPEC mode=%s next=%s prompt=%q", tc.name, record.quests[1], record.prompts[1])
				return
			}
			// The native Quest adapter has a JSON contract; opaque-text engines are
			// covered separately at the common worker's text fallback boundary.
			_, e := engine.Execute(t.Context(), lease.ToTaskLease(), &executor.Workspace{RootDir: t.TempDir()})
			if e == nil {
				t.Fatal("invalid native spec reached an engine")
			}
			if tc.name == "empty" && !errors.Is(e, runcomposition.ErrEmptyTaskSpec) {
				t.Fatalf("empty native spec lost typed cause: %v", e)
			}
			record.mu.Lock()
			attempts := len(record.quests)
			record.mu.Unlock()
			if attempts != 0 {
				t.Fatalf("invalid native spec invoked CLI: %d", attempts)
			}
			var stored []byte
			if e = f.store.DB().QueryRow("SELECT task_spec FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&stored); e != nil {
				t.Fatal(e)
			}
			if string(stored) != string(original) {
				t.Fatal("decoder test rewrote durable accepted spec")
			}
			t.Logf("PARITY_SPEC mode=%s refused_before_cli=true", tc.name)
		})
	}
}
