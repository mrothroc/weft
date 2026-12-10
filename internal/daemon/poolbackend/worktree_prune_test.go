package poolbackend

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type worktreeClearanceHold struct{ remaining time.Duration }

func (h worktreeClearanceHold) Remaining() time.Duration { return h.remaining }
func (worktreeClearanceHold) End(context.Context) error  { return nil }

type worktreeClearanceFunc func(context.Context, executor.WorktreeRecord) (poolstore.WorktreeClearanceHold, string, error)

func (f worktreeClearanceFunc) Begin(ctx context.Context, record executor.WorktreeRecord) (poolstore.WorktreeClearanceHold, string, error) {
	return f(ctx, record)
}

func pruneFixtureGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestCoreWorktreePruneRun(t *testing.T) {
	for _, mode := range []string{"terminal", "live", "clearance", "clearance-error", "changed-record", "finalize-failure", "pre-entry"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			pruneFixtureGit(t, root, "init", "-q")
			pruneFixtureGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "initial")
			runtimeDir := filepath.Join(t.TempDir(), "runtime")
			if err := os.Mkdir(runtimeDir, 0700); err != nil {
				t.Fatal(err)
			}
			layout, err := runtimepath.Resolve(runtimeDir, "")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
			s, err := poolstore.Open(ctx, root, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			session := poolstore.WorkerSession{ProjectRoot: root, WorkerID: "worker", SessionInstance: "session"}
			if err := s.Register(ctx, poolstore.Registration{
				WorkerSession: session, Target: "local", Engines: []string{"engine"}, Capacity: 1,
			}); err != nil {
				t.Fatal(err)
			}
			run, err := s.BeginAdmission(ctx, poolstore.EnqueueRequest{RunID: "core-prune", AdmissionKey: "fixture", AdmissionDigest: "digest",
				DispatchedAt: now, Target: "local", RequiredEngine: "engine", TaskRef: "task", Request: []byte(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.PublishAdmission(ctx, run.AdmissionRef()); err != nil {
				t.Fatal(err)
			}
			offer, err := s.AcquireNext(ctx, poolstore.AcquireNextRequest{WorkerSession: session, OperationKey: "offer", TTL: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			execution := offer.ExecutionRef(root)
			ref := execution.Binding.Lease
			provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
				BaseDir: layout.Workspaces(), SourceRoot: root,
				Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: now},
			})
			if err != nil {
				t.Fatal(err)
			}
			ws, err := provider.Provision(ctx, executor.ProvisionOpts{RunID: run.RunID, TaskID: run.TaskRef, Lease: ref})
			if err != nil {
				t.Fatal(err)
			}
			recorder := provider.(executor.WorkspaceDispositionRecorder)
			if err := recorder.RecordWorkspaceDisposition(ctx, ws, executor.WorktreeCleanupReady); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "live":
			case "pre-entry":
				if err := s.Abort(ctx, poolstore.AbortRequest{ExecutionRef: execution, OperationKey: "abort"}); err != nil {
					t.Fatal(err)
				}
			default:
				if err := s.AckExecution(ctx, execution); err != nil {
					t.Fatal(err)
				}
				if _, err := s.SettleTerminal(ctx, poolstore.TerminalRequest{
					ExecutionRef: execution, OperationKey: "terminal", Kind: poolstore.TerminalComplete,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "pre-entry" {
				slot, reason := executor.LockManagedPreEntryRecovery(ctx, layout.Workspaces(), root, ws.RootDir,
					executor.ManagedEffectRecoveryKey{Lease: ref, RunID: run.RunID, TaskID: run.TaskRef, Attempt: execution.Binding.Run.Attempt})
				if slot == nil {
					t.Fatalf("lock ready record: %s", reason)
				}
				reason = slot.AssessRetired()
				slot.Close()
				if reason != "" {
					t.Fatalf("close entry before setting proof: %s", reason)
				}
			}
			credentials := ref.Token + " " + offer.Grant.LeaseToken
			clearanceErr := errors.New("clearance interrupted " + credentials)
			finalizeErr := errors.New("finalization interrupted " + credentials)
			p := WorktreePrune{Store: s, Clearance: worktreeClearanceFunc(func(ctx context.Context, record executor.WorktreeRecord) (poolstore.WorktreeClearanceHold, string, error) {
				switch mode {
				case "clearance":
					return nil, "recovery-reference " + credentials, nil
				case "clearance-error":
					return nil, "", clearanceErr
				case "changed-record":
					return worktreeClearanceHold{remaining: time.Hour}, "", recorder.RecordWorkspaceDisposition(ctx, ws, executor.WorktreeRecoveryUnsettled)
				}
				return worktreeClearanceHold{remaining: time.Hour}, "", nil
			})}
			if mode == "finalize-failure" {
				p.Finalize = func(context.Context, string, executor.WorktreeRecord) error { return finalizeErr }
			}
			summary, err := p.Run(ctx, root, layout, now)
			if summary.Scanned != 1 {
				t.Fatalf("scanned = %d, want one managed workspace, error = %v", summary.Scanned, err)
			}
			encoded, encodeErr := json.Marshal(summary)
			if encodeErr != nil || strings.Contains(string(encoded), offer.Grant.LeaseToken) || strings.Contains(string(encoded), ref.Token) {
				t.Fatalf("summary exposed a lease identity or could not be encoded: %v", encodeErr)
			}
			if err != nil && (strings.Contains(err.Error(), ref.Token) || strings.Contains(err.Error(), offer.Grant.LeaseToken)) {
				t.Fatal("prune error exposed a lease identity")
			}
			wantReason := ""
			switch mode {
			case "live":
				wantReason = "live-lease"
			case "clearance":
				wantReason = "recovery-reference [redacted] [redacted]"
			case "clearance-error":
				wantReason = "inspection-hold"
				if !errors.Is(err, clearanceErr) {
					t.Fatalf("clearance error = %v", err)
				}
			case "changed-record":
				wantReason = "prune-error"
				if err == nil || !strings.Contains(err.Error(), "workspace record changed") {
					t.Fatalf("changed record error = %v", err)
				}
			case "finalize-failure":
				wantReason = "metadata-finalization-failed"
				if !errors.Is(err, finalizeErr) {
					t.Fatalf("finalization error = %v", err)
				}
			case "pre-entry":
				wantReason = "pre-entry-proof-restored"
			}
			if err != nil && mode != "finalize-failure" && mode != "changed-record" && mode != "clearance-error" {
				t.Fatal(err)
			}
			if wantReason != "" && (summary.Deleted != 0 || len(summary.Retained) != 1 ||
				summary.Retained[0].WorkspaceID != ws.ID || summary.Retained[0].Reason != wantReason) {
				t.Fatalf("unexpected retention (want %q)", wantReason)
			}
			if mode != "terminal" && mode != "finalize-failure" {
				if _, err := os.Stat(ws.RootDir); err != nil {
					t.Fatalf("retained tree missing: %v", err)
				}
			}
			if mode == "pre-entry" || mode == "finalize-failure" {
				p.Finalize = nil
				summary, err = p.Run(ctx, root, layout, now)
				if err != nil || summary.Scanned != 1 {
					t.Fatalf("retry scanned = %d, error = %v", summary.Scanned, err)
				}
			}
			if mode == "terminal" || mode == "pre-entry" || mode == "finalize-failure" {
				if summary.Deleted != 1 || len(summary.Retained) != 0 {
					t.Fatalf("prune deleted %d and retained %d", summary.Deleted, len(summary.Retained))
				}
				if _, err := os.Stat(filepath.Dir(ws.RootDir)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("workspace slot was not finalized: %v", err)
				}
				if strings.Contains(pruneFixtureGit(t, root, "worktree", "list", "--porcelain"), ws.RootDir) {
					t.Fatal("pruned worktree remains registered with Git")
				}
			}
		})
	}
}
