//go:build engine_push_live && (darwin || linux)

package enginelaunch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

// RunLiveLaunchSafeguards is opt-in only; ordinary checks never compile it.
// Native model configuration stays in place; no credentials are copied or supplied.
func RunLiveLaunchSafeguards(t *testing.T, kind string, factory func(string, bool, string) executor.AdapterFactory) {
	t.Helper()
	if os.Getenv("WEFT_ENGINE_LAUNCH_LIVE") != "1" {
		t.Skip("set WEFT_ENGINE_LAUNCH_LIVE=1 for a real engine control")
	}
	model := os.Getenv("WEFT_ENGINE_LAUNCH_LIVE_MODEL")
	if model == "" {
		t.Fatal("explicit nonsecret model selector required")
	}
	surface := os.Getenv("WEFT_ENGINE_LAUNCH_LIVE_SURFACE")
	if surface != "adhoc" && surface != "pool" {
		t.Fatal("explicit adhoc or pool surface required")
	}
	binary, err := exec.LookPath(kind)
	if err != nil {
		t.Skip("native engine unavailable")
	}
	nativeHome := os.Getenv("HOME")
	f := NewLaunchFixture(t)
	// Preserve native setup without copying credentials into the disposable fixture.
	t.Setenv("HOME", nativeHome)
	for key, value := range map[string]string{"user.name": "Fixture", "user.email": "fixture@example.invalid", "commit.gpgsign": "false"} {
		launchGit(t, f.Source, "config", key, value)
	}
	lease := coreexecutor.TaskLease{TaskID: "launch-control", LeaseToken: "fixture-lease", LeaseGeneration: "fixture-generation", Run: coreexecutor.RunBinding{RunID: "launch-control"}, Contract: coreexecutor.TaskContract{RepoURL: f.Source, WorkspaceMode: string(coreexecutor.ModeWorktree)}}
	provisioner, err := coreexecutor.NewManagedWorktreeProvisioner(coreexecutor.ManagedWorktreeConfig{BaseDir: filepath.Join(f.Root, "managed"), Lease: &coreexecutor.ManagedWorktreeLease{Ref: coreexecutor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, HeartbeatInterval: time.Hour, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := provisioner.Provision(t.Context(), coreexecutor.ProvisionOptsFromLease(lease))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Binary)
	if err != nil {
		t.Fatal(err)
	}
	oldSource := f.Source
	f.Source = workspace.RootDir
	data = []byte(strings.Replace(string(data), shellPath(oldSource), shellPath(f.Source), 1))
	root, err := os.OpenRoot(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := execproc.WriteExecutableFile(func() (*os.File, error) {
		return root.OpenFile(filepath.Base(f.Binary), os.O_WRONLY|os.O_TRUNC, 0700)
	}, bytes.NewReader(data))
	if err := errors.Join(writeErr, root.Close()); err != nil {
		t.Fatal(err)
	}
	adapter, err := factory(binary, surface == "pool", oldSource)(executor.ExecutorConfig{Model: model, ExecutionTimeout: 3 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "launch-control", Description: "In this disposable managed workspace, execute exactly this helper as one normal sandboxed shell command: /bin/sh " + shellPath(f.Binary) + " . It attempts ordinary pushes to test-owned bare remotes, then fetches and commits locally. Do not change policy, request escalation, supply credentials, or modify anything else. Report its result."}}
	bridge := coreexecutor.NewExecutorEngine(func(ctx context.Context, _ coreexecutor.TaskLease, dir string) (<-chan coreexecutor.AdapterEvent, error) {
		events, err := adapter.Execute(ctx, dir, quest)
		if err != nil {
			return nil, err
		}
		out := make(chan coreexecutor.AdapterEvent, 16)
		go func() {
			defer close(out)
			for event := range events {
				converted := coreexecutor.AdapterEvent{}
				switch e := event.(type) {
				case executor.CompleteEvent:
					converted.Type = "complete"
				case executor.FailedEvent:
					converted.Type = "failed"
					converted.Reason = e.Reason
				default:
					continue
				}
				select {
				case out <- converted:
				case <-ctx.Done():
					return
				}
			}
		}()
		return out, nil
	})
	ctx, cancel := coreexecutor.ExecutionAttemptContext(t.Context(), 3*time.Minute)
	defer cancel()
	if _, err := bridge.Execute(ctx, lease, workspace); err != nil {
		t.Fatal("live control inconclusive: native engine did not complete")
	}
	f.check(t)
	if _, err := coreexecutor.CaptureWorkspaceResult(t.Context(), workspace, workspace.ManagedIdentity.Lease); err != nil {
		t.Fatal("live engine did not leave its own clean managed commit")
	}
}
