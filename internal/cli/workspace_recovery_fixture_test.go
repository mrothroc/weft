package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

type recoveryCommandFixture struct {
	source string
	layout runtimepath.Layout
	host   *adhoclease.Store
}

func newRecoveryCommandFixture(t *testing.T) *recoveryCommandFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	source := committedRuntimeSource(t)
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(source, ".weft", "daemon.db")
	journal := admissionstore.New(path)
	// Initialize through the production admission opener, never ad hoc DDL.
	_, _, err = journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "recovery", Kind: "enqueue", Key: "bootstrap", Digest: "bootstrap", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return "bootstrap-run" })
	if err != nil {
		t.Fatal(err)
	}
	authorityConfig, err := admissionstore.New(path).AdhocConfig(t.Context(), layout, runtimepath.Capture())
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
	return &recoveryCommandFixture{source, layout, host}
}

func (f *recoveryCommandFixture) workspace(t *testing.T, name, fault string) (executor.WorktreeRecord, string) {
	t.Helper()
	journal := admissionstore.New(filepath.Join(f.source, ".weft", "daemon.db"))
	r, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "recovery", Kind: "enqueue", Key: name, Digest: name, Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return name })
	if err != nil {
		t.Fatal(err)
	}
	a, err := journal.Stamp(t.Context(), r, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var taskRef string
	if strings.HasPrefix(fault, "provider-") || fault == "settled-binding" {
		taskRef = "fixture-task"
	}
	g, err := f.host.Acquire(t.Context(), adhoclease.GrantRequest{Admission: a, SourceRoot: f.source, TaskRef: taskRef, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ref := g.Run.Lease
	if fault == "pool" {
		ref.Token = "pool-token"
	}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: f.source, BaseDir: f.layout.Workspaces(), Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(t.Context(), executor.ProvisionOpts{RunID: g.Run.RunID, TaskID: taskRef, Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.RootDir, "retained-output"), bytes.Repeat([]byte("x"), 8192), 0600); err != nil {
		t.Fatal(err)
	}
	if fault == "non-held" {
		if err := p.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(t.Context(), ws, executor.WorktreeCleanupReady); err != nil {
			t.Fatal(err)
		}
	}
	if fault == "settled-binding" {
		f.archiveSettledBinding(t, g)
	} else if fault == "terminal-complete" || fault == "terminal-complete-cleanup" {
		if fault == "terminal-complete-cleanup" {
			if err := p.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(t.Context(), ws, executor.WorktreeCleanupReady); err != nil {
				t.Fatal(err)
			}
		}
		op, err := adhoclease.NewOperation("complete", executor.RunResult{Success: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.host.ApplyLocal(executor.WithLeaseBinding(t.Context(), g.Binding()), g, op); err != nil {
			t.Fatal(err)
		}
		if err := f.host.Fence(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	} else if fault == "terminal-fail" || fault == "drain-recovered-terminal" {
		op, err := adhoclease.NewOperation("fail", map[string]string{"reason": "fixture failure"})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.host.ApplyLocal(executor.WithLeaseBinding(t.Context(), g.Binding()), g, op); err != nil {
			t.Fatal(err)
		}
		disposition := executor.WorktreeRecoveryUnsettled
		if fault == "drain-recovered-terminal" {
			disposition = executor.WorktreeInspectionOnly
		}
		if err := p.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(t.Context(), ws, disposition); err != nil {
			t.Fatal(err)
		}
		if fault == "drain-recovered-terminal" {
			f.insertRecoveredDrain(t, g)
		}
		if err := f.host.Fence(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	} else if strings.HasPrefix(fault, "inspection") || taskRef != "" {
		event := executor.EscalationEvent{
			TaskID:   taskRef,
			Reason:   "operator input",
			Metadata: map[string]string{"worktree_path": ws.RootDir},
		}
		if fault == "inspection-checkpoint" {
			event.Reason = executor.EscalationReasonGateInvocationBlocked
		}
		if taskRef != "" {
			f.providerEscalation(t, g, event, fault == "provider-refused")
		} else {
			if err := f.host.NewReporter(g, nil).AckTask(executor.WithLeaseBinding(t.Context(), g.Binding()), g.Run.Lease.Token); err != nil {
				t.Fatal(err)
			}
			op, err := adhoclease.NewOperation("escalate", event)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.host.ApplyLocal(t.Context(), g, op); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(t.Context(), ws, executor.WorktreeInspectionOnly); err != nil {
			t.Fatal(err)
		}
		if err := f.host.Fence(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	} else if fault != "live" {
		if fault != "unknown" {
			d := map[string]any{"version": 1, "run_id": g.Run.RunID, "stage": "compose", "visit": 1, "workspace_id": ws.ID, "workspace_root": ws.RootDir, "disposition": "recovery-unsettled", "validation": "unvalidated", "outputs": []map[string]string{{"name": "result", "path": ".weft/artifacts/result.md", "observation": "present"}}}
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			reason := fmt.Sprintf("fixture failure\n%s\nWEFT_ARTIFACT_RECOVERY_V1:%d\n", raw, len(raw))
			op, err := adhoclease.NewOperation("fail", map[string]string{"reason": reason})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.host.ApplyLocal(executor.WithLeaseBinding(t.Context(), g.Binding()), g, op); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.host.Fence(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := executor.DiscoverManagedWorktrees(t.Context(), f.layout.Workspaces(), f.source)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Record != nil && e.Record.WorkspaceID == ws.ID {
			raw, err := json.Marshal(e.Record)
			if err != nil {
				t.Fatal(err)
			}
			return *e.Record, fmt.Sprintf("%x", sha256.Sum256(raw))
		}
	}
	t.Fatal("fixture workspace not discovered")
	return executor.WorktreeRecord{}, ""
}

func (f *recoveryCommandFixture) insertRecoveredDrain(t *testing.T, g adhoclease.Grant) {
	t.Helper()
	ctx := t.Context()
	db := f.settledBindingDB(t)
	const executionID = "fixture-recovered-execution"
	now := timefmt.Format(time.Now().UTC())
	receipt, err := json.Marshal(execproc.ProcessEvidence{Nonce: executionID, Joined: true})
	if err != nil {
		t.Fatal(err)
	}
	observation, err := adhoclease.NewOperation("recovery_observation", adhoclease.RecoveryObservation{
		Proof: "fixture", Sequence: 1, AuditID: "fixture-audit", ObservedAt: now, Recovered: []string{executionID},
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO adhoc_execution_drains
		(execution_id,lease_token,runner_pid,runner_start_identity,phase,drain_receipt,updated_at)
		VALUES(?,?,?,?,'unknown',?,?)`, executionID, g.Run.Lease.Token, 1, "fixture", receipt, now); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(f.host.Receipt(g, observation))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO adhoc_operations
		(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,receipt,created_at,confirmed_at)
		VALUES(?,?,?,?,?,?,?,?,'confirmed',?,?,?)`, observation.ID, g.Run.Lease.Token, g.Run.RunID, g.Run.Attempt, g.Run.Lease.Generation, observation.Kind, observation.Digest, []byte(observation.Payload), raw, now, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func (f *recoveryCommandFixture) providerEscalation(t *testing.T, g adhoclease.Grant, event executor.EscalationEvent, refused bool) {
	t.Helper()
	ctx := t.Context()
	b, err := f.host.RequestTaskBinding(ctx, g, "provider", "store", "operator")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := f.host.ReferenceKeys(ctx, "provider")
	if err != nil {
		t.Fatal(err)
	}
	scope := daemonproto.AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: g.TaskRef, TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: g.SourceRoot}
	effect := func(kind, phase, refusal string, archivedEvent *executor.EscalationEvent) {
		t.Helper()
		command, err := json.Marshal(daemonproto.TaskAdhocCommand{Event: archivedEvent})
		if err != nil {
			t.Fatal(err)
		}
		issued, err := f.host.IssueTaskEffect(ctx, g, b, adhoclease.TaskEffectRequest{Scope: scope, VerificationKeys: keys, OperationID: kind + "-operation", Kind: kind, Command: command})
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := daemonproto.NewAdhocEffectReceipt(issued, phase, refusal)
		if err != nil {
			t.Fatal(err)
		}
		if phase != "refused" {
			receipt.Event = archivedEvent
		}
		raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.host.ResolveTaskEffect(ctx, g, issued, raw); err != nil {
			t.Fatal(err)
		}
	}
	effect("reserve", "reserved", "", nil)
	if err := f.host.ActivateTaskBinding(ctx, g, b); err != nil {
		t.Fatal(err)
	}
	if refused {
		effect("escalate", "refused", "fixture policy refusal", &event)
	} else {
		effect("escalate", "closing", "", &event)
	}
	if err := f.host.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	effect("release", "closed", "", nil)
}

func recoveryCommand(t *testing.T, name string) *cobra.Command {
	t.Helper()
	cmd, rest, err := workspaceCmd.Find([]string{name})
	if err != nil || cmd == workspaceCmd || len(rest) != 0 {
		t.Fatalf("AC6 workspace %s command is unavailable: %v", name, err)
	}
	return cmd
}

func callRecoveryCommand(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	return callRecoveryCommandContext(t, context.Background(), cmd, args...)
}

func callRecoveryCommandContext(t *testing.T, ctx context.Context, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetContext(ctx)
	restore := newInvocation().bind(rootCmd)
	t.Cleanup(restore)
	t.Cleanup(func() { cmd.SetOut(nil); cmd.SetErr(nil); cmd.SetContext(context.Background()) })
	if err := cmd.ParseFlags(args); err != nil {
		return out.String(), err
	}
	if cmd.Args != nil {
		if err := cmd.Args(cmd, cmd.Flags().Args()); err != nil {
			return out.String(), err
		}
	}
	err := cmd.RunE(cmd, cmd.Flags().Args())
	return out.String(), err
}

// Optional fixture artifacts go only to an explicitly selected private temp
// directory. The supervising test runner copies them after the suite exits.
func saveRecoveryExample(t *testing.T, name, text string) {
	t.Helper()
	dir := os.Getenv("GO_WEFT_RECOVERY_TEST_EXAMPLES")
	if dir == "" {
		return
	}
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.Base(name) != name {
		t.Fatal("example export must be a private temp descendant")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	file, err := root.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
