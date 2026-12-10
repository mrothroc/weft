package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestConfiguredGitRefsPinsOriginalDestinations(t *testing.T) {
	_, ws := resultFixture(t)
	remote := filepath.Join(t.TempDir(), "original.git")
	worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", remote)
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:refs/heads/proof")
		worktreeCharacterizationGit(t, w.RootDir, "remote", "remove", "origin")
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var violation *ExternalEffectViolationError
	if !errors.As(err, &violation) || len(violation.Evidence.Changes) != 1 || violation.Evidence.Changes[0].Ref != "refs/heads/proof" {
		t.Fatalf("original destination hidden: %v", err)
	}
}

func TestExternalEffectEvidenceOrdering(t *testing.T) {
	for _, mode := range []string{"unchanged", "settlement_failure", "violation_write_failure", "parent_cancelled", "attempt_cancelled"} {
		t.Run(mode, func(t *testing.T) {
			_, ws := resultFixture(t)
			remote := filepath.Join(t.TempDir(), "remote.git")
			worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", remote)
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			attempt, stop := context.WithCancel(ctx)
			defer stop()
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				r, err := readWorktreeRecord(path)
				if err != nil || r.ExternalEffect.Status != "pending" {
					t.Fatalf("engine lacks pending: %+v %v", r, err)
				}
				switch mode {
				case "violation_write_failure":
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:refs/heads/proof")
					fallthrough
				case "settlement_failure":
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				case "parent_cancelled":
					cancel()
				case "attempt_cancelled":
					stop()
				}
				return gate.StageOutput{Data: "result"}, nil
			}}
			output, err := executeObservedFixture(ctx, attempt, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			switch mode {
			case "unchanged", "attempt_cancelled":
				if err != nil || output.Data != "result" {
					t.Fatalf("lost settled result: %+v %v", output, err)
				}
				r, e := readWorktreeRecord(path)
				if e != nil || r.ExternalEffect.Status != "unchanged" {
					t.Fatalf("output before durable settlement: %+v %v", r, e)
				}
			case "parent_cancelled":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("parent cancellation: %v", err)
				}
				r, e := readWorktreeRecord(path)
				if e != nil || r.ExternalEffect.Status != "pending" {
					t.Fatalf("cancelled run settled: %+v %v", r, e)
				}
			default:
				var recovery *ExternalEffectRecoveryError
				if !errors.As(err, &recovery) {
					t.Fatalf("missing recovery: %v", err)
				}
				var violation *ExternalEffectViolationError
				if errors.As(err, &violation) != (mode == "violation_write_failure") {
					t.Fatalf("lost concrete violation: %v", err)
				}
			}
		})
	}
}

func TestCheckpointExternalEffectHoldBeforeResume(t *testing.T) {
	for _, status := range []string{"unstarted", "unchanged", "pending", "violation", "legacy", "missing"} {
		t.Run(status, func(t *testing.T) {
			_, ws := resultFixture(t)
			if status == "unchanged" {
				engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
				if _, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
			r, err := readWorktreeRecord(path)
			if err != nil {
				t.Fatal(err)
			}
			if status == "legacy" {
				r.Version = 3
				r.ExternalEffect = nil
			} else if status != "unstarted" && status != "unchanged" {
				digest := strings.Repeat("a", 64)
				r.ExternalEffect = &ExternalEffectRecord{Scope: ExternalEffectScope, Ordinal: 1, Status: status, ConfigDigest: digest, BaselineDigest: digest}
				if status == "unchanged" || status == "violation" {
					r.ExternalEffect.PostDigest = digest
				}
			}
			if status == "missing" {
				err = os.Remove(path)
			} else {
				err = writeWorktreeRecord(path, *r)
			}
			if err != nil {
				t.Fatal(err)
			}
			cp := &GateCheckpoint{WorkspacePath: ws.RootDir, TaskID: ws.TaskID, LeaseToken: ws.ManagedIdentity.Lease.Token, LeaseGeneration: ws.ManagedIdentity.Lease.Generation}
			err = CheckCheckpointExternalEffects(t.Context(), cp, true)
			var recovery *ExternalEffectRecoveryError
			held := status != "unstarted" && status != "unchanged"
			if errors.As(err, &recovery) != held {
				t.Fatalf("status %s: %v", status, err)
			}
		})
	}
	cp := &GateCheckpoint{WorkspacePath: filepath.Join(t.TempDir(), "legacy")}
	if err := CheckCheckpointExternalEffects(t.Context(), cp, false); err != nil {
		t.Fatal(err)
	}
}

func TestExternalEffectProfileAdmission(t *testing.T) {
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{Data: "legacy"}, nil }}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, TaskLease{}, &Workspace{}, ExternalEffectInvocation{Required: true})
	var profile *ExternalEffectProfileError
	if !errors.As(err, &profile) {
		t.Fatalf("required profile silently downgraded: %v", err)
	}
	out, err := executeObservedFixture(t.Context(), t.Context(), engine, TaskLease{}, &Workspace{}, ExternalEffectInvocation{})
	if err != nil || out.Data != "legacy" {
		t.Fatalf("explicit legacy behavior lost: %v", err)
	}
}

func TestExternalEffectPendingWriteFailure(t *testing.T) {
	_, ws := resultFixture(t)
	directory := filepath.Dir(ws.RootDir)
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(directory, 0700); err != nil {
			t.Error(err)
		}
	}()
	probe := filepath.Join(directory, "permission-control")
	if err := os.WriteFile(probe, []byte("control"), 0600); err == nil {
		_ = os.Remove(probe)
		t.Skip("filesystem permits writes despite directory permissions")
	}
	calls := 0
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { calls++; return gate.StageOutput{}, nil }}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	if !errors.As(err, &recovery) || calls != 0 {
		t.Fatalf("pending write failure entered engine: calls=%d err=%v", calls, err)
	}
}

// A checkpoint whose workspace path is not absolute has no location for its
// evidence. The check refuses it, managed or not, and never reads a record
// relative to the process working directory.
func TestCheckpointExternalEffectRefusesNonAbsoluteWorkspacePath(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, worktreeRecordFileName), []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(cwd, worktreeRecordFileName), 0); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	for _, path := range []string{"", "workspace", filepath.Join("nested", "workspace")} {
		for _, required := range []bool{true, false} {
			err := CheckCheckpointExternalEffects(t.Context(), &GateCheckpoint{WorkspacePath: path}, required)
			var recovery *ExternalEffectRecoveryError
			if !errors.As(err, &recovery) || recovery.Err == nil || !strings.Contains(recovery.Err.Error(), "not absolute") {
				t.Fatalf("path %q required=%v: err = %v, want recovery refusing a non-absolute path", path, required, err)
			}
		}
	}
}
