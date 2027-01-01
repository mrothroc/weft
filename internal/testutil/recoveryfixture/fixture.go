package recoveryfixture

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

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type OpenAttachment func(context.Context, string, runtimepath.Layout, runtimepath.Inputs) (*adhoclease.EffectAttachment, error)

type Fixture struct {
	Source          string
	Layout          runtimepath.Layout
	Host            *adhoclease.Store
	IssuerDirectory string
	newStore        func(string) *admissionstore.Store
	open            OpenAttachment
}

func New(t *testing.T, newStore func(string) *admissionstore.Store, open OpenAttachment) *Fixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	source := clifixture.CommittedRuntimeSource(t)
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(source, ".weft", "daemon.db")
	journal := newStore(path)
	// Initialize through the production admission opener, never ad hoc DDL.
	_, _, err = journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "recovery", Kind: "enqueue", Key: "bootstrap", Digest: "bootstrap", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return "bootstrap-run" })
	if err != nil {
		t.Fatal(err)
	}
	authorityConfig, err := newStore(path).AdhocConfig(t.Context(), layout, runtimepath.Capture())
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
	return &Fixture{Source: source, Layout: layout, Host: host, IssuerDirectory: authorityConfig.IssuerDirectory, newStore: newStore, open: open}
}

func (f *Fixture) Workspace(t *testing.T, name, fault string) (executor.WorktreeRecord, string) {
	t.Helper()
	journal := f.newStore(filepath.Join(f.Source, ".weft", "daemon.db"))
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
	g, err := f.Host.Acquire(t.Context(), adhoclease.GrantRequest{Admission: a, SourceRoot: f.Source, TaskRef: taskRef, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	emptyFailure := fault == "empty-fail" || strings.HasPrefix(fault, "provider-empty-fail")
	if emptyFailure {
		if err := os.WriteFile(filepath.Join(f.Source, "README"), []byte("base\n"), 0600); err != nil {
			t.Fatal(err)
		}
		clifixture.WorkspaceGit(t, f.Source, "add", "README")
		clifixture.WorkspaceGit(t, f.Source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "base")
	}
	ref := g.Run.Lease
	if fault == "pool" {
		ref.Token = "pool-token"
	}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: f.Source, BaseDir: f.Layout.Workspaces(), Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(t.Context(), executor.ProvisionOpts{RunID: g.Run.RunID, TaskID: taskRef, Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	if !emptyFailure {
		if err := os.WriteFile(filepath.Join(ws.RootDir, "retained-output"), bytes.Repeat([]byte("x"), 8192), 0600); err != nil {
			t.Fatal(err)
		}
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
		if err := f.Host.ApplyLocal(executor.WithLeaseBinding(t.Context(), g.Binding()), g, op); err != nil {
			t.Fatal(err)
		}
		if err := f.Host.Fence(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	} else if emptyFailure && taskRef != "" {
		f.providerTerminal(t, g, ws, nil, fault == "provider-empty-fail-refused")
	} else if fault == "empty-fail" || fault == "terminal-fail" || fault == "drain-recovered-terminal" {
		if emptyFailure {
			f.observeEmpty(t, g, ws)
		}
		op, err := adhoclease.NewOperation("fail", map[string]string{"reason": "fixture failure"})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Host.ApplyLocal(executor.WithLeaseBinding(t.Context(), g.Binding()), g, op); err != nil {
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
		if err := f.Host.Fence(t.Context(), g); err != nil {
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
			f.providerTerminal(t, g, ws, &event, fault == "provider-refused")
		} else {
			if err := f.Host.NewReporter(g, nil).AckTask(executor.WithLeaseBinding(t.Context(), g.Binding()), g.Run.Lease.Token); err != nil {
				t.Fatal(err)
			}
			op, err := adhoclease.NewOperation("escalate", event)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Host.ApplyLocal(t.Context(), g, op); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(t.Context(), ws, executor.WorktreeInspectionOnly); err != nil {
			t.Fatal(err)
		}
		if err := f.Host.Fence(t.Context(), g); err != nil {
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
			if err := f.Host.ApplyLocal(executor.WithLeaseBinding(t.Context(), g.Binding()), g, op); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Host.Fence(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := executor.DiscoverManagedWorktrees(t.Context(), f.Layout.Workspaces(), f.Source)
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

func (f *Fixture) insertRecoveredDrain(t *testing.T, g adhoclease.Grant) {
	t.Helper()
	ctx := t.Context()
	db := f.SettledBindingDB(t)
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
	raw, err := json.Marshal(f.Host.Receipt(g, observation))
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

func (f *Fixture) providerTerminal(t *testing.T, g adhoclease.Grant, ws *executor.Workspace, event *executor.EscalationEvent, refused bool) {
	t.Helper()
	ctx := t.Context()
	b, err := f.Host.RequestTaskBinding(ctx, g, "provider", "store", "operator")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := f.Host.ReferenceKeys(ctx, "provider")
	if err != nil {
		t.Fatal(err)
	}
	scope := daemonproto.AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: g.TaskRef, TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: g.SourceRoot}
	effect := func(kind, phase, refusal string, archivedEvent *executor.EscalationEvent) {
		t.Helper()
		cmd := daemonproto.TaskAdhocCommand{Event: archivedEvent}
		if kind == "fail" {
			cmd.Message = "fixture failure"
		}
		command, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		issued, err := f.Host.IssueTaskEffect(ctx, g, b, adhoclease.TaskEffectRequest{Scope: scope, VerificationKeys: keys, OperationID: kind + "-operation", Kind: kind, Command: command})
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
		if err := f.Host.ResolveTaskEffect(ctx, g, issued, raw); err != nil {
			t.Fatal(err)
		}
	}
	effect("reserve", "reserved", "", nil)
	if err := f.Host.ActivateTaskBinding(ctx, g, b); err != nil {
		t.Fatal(err)
	}
	kind := "escalate"
	if event == nil {
		f.observeEmpty(t, g, ws)
		kind = "fail"
	}
	if refused {
		effect(kind, "refused", "fixture policy refusal", event)
	} else {
		effect(kind, "closing", "", event)
	}
	if err := f.Host.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	effect("release", "closed", "", nil)
}

type emptyEngine struct{}

func (emptyEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, nil
}

func (f *Fixture) observeEmpty(t *testing.T, g adhoclease.Grant, ws *executor.Workspace) {
	t.Helper()
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	ctx = executor.WithManagedEntryCheck(ctx, func(ctx context.Context) error { _, err := f.Host.Renew(ctx, g); return err })
	lease := executor.TaskLease{Run: g.Run, TaskID: g.TaskRef, LeaseToken: g.Run.Lease.Token, LeaseGeneration: g.Run.Lease.Generation}
	observer := f.Host.NewProcessObserver(g)
	nonce := ws.ID
	if err := observer.BeforeStart(ctx, nonce); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.ExecuteObserved(ctx, ctx, emptyEngine{}, lease, ws, executor.ExternalEffectInvocation{Required: true}); err != nil {
		t.Fatal(err)
	}
	if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: nonce, Joined: true, DrainKnown: true}); err != nil {
		t.Fatal(err)
	}
}
