//go:build darwin || linux

package adhoctest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func sharedFactory(root string, layout runtimepath.Layout) (executor.Provisioner, error) {
	return executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: root, BaseDir: layout.Workspaces()})
}

func TestAdhocPrivateStoreForeignPush(t *testing.T) {
	// A local path lets v1 inspect the bare object graph. The control uses
	// an SSH-shaped endpoint served entirely by the fixture's upload-pack
	// so the foreign commit is available only through its advertisement.
	for _, mode := range []string{"private", "control", "local_workflow"} {
		t.Run(mode, func(t *testing.T) {
			legacy := mode == "control"
			t.Setenv("GIT_CONFIG_COUNT", "0")
			root, e, gates, a, d := New(t, mode == "local_workflow")
			dir := t.TempDir()
			bare := filepath.Join(dir, "shared.git")
			Git(t, root, "clone", "--bare", "--no-local", root, bare)
			Git(t, dir, "clone", "--no-local", bare, "writer")
			writer := filepath.Join(dir, "writer")
			endpoint := "ssh://fixture.invalid/shared.git"
			if mode == "local_workflow" {
				endpoint = bare
			}
			Git(t, root, "remote", "add", "origin", endpoint)
			accessed := filepath.Join(dir, "advertisement")
			if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\ncase \"$*\" in *fixture.invalid*shared.git*) printf x >> '"+accessed+"' ;; *) exit 1;; esac\nexec git upload-pack '"+bare+"'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			if !strings.HasPrefix(Git(t, root, "ls-remote", endpoint, "HEAD"), Git(t, root, "rev-parse", "HEAD")+"\t") {
				t.Fatal("shared fixture is not serving source HEAD")
			}
			if err := os.Remove(accessed); err != nil && mode != "local_workflow" {
				t.Fatal(err)
			}
			if legacy {
				a.Provisioner = sharedFactory
			}
			var slot, branch, head string
			a.EngineFactory = func(string) (executor.RuntimeEngine, error) {
				return branchTestEngine(func(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
					slot = filepath.Dir(w.RootDir)
					branch = "refs/heads/weft/lease/" + w.ID
					if !legacy {
						store := filepath.Join(slot, "private.git")
						if Git(t, store, "rev-parse", "--is-bare-repository") != "true" || Git(t, store, "rev-parse", "HEAD") != Git(t, root, "rev-parse", "HEAD") {
							t.Error("missing private seed")
						}
						if Git(t, w.RootDir, "remote") != "origin" || Git(t, w.RootDir, "remote", "get-url", "--all", "origin") != store || Git(t, w.RootDir, "remote", "get-url", "--all", "--push", "origin") != store {
							t.Error("expected sole private origin")
						}
					}
					Git(t, writer, "-c", "user.name=Foreign", "-c", "user.email=f@example.invalid", "commit", "--allow-empty", "-qm", "foreign")
					Git(t, writer, "push", "origin", "HEAD")
					if Git(t, bare, "rev-parse", "HEAD") != Git(t, writer, "rev-parse", "HEAD") {
						t.Error("foreign push absent")
					}
					o, err := e.Execute(ctx, l, w)
					head = Git(t, w.RootDir, "rev-parse", "HEAD")
					return o, err
				}), nil
			}
			out, err := dispatch.NewService(d).Dispatch(execproc.WithProcessIdentityProbe(t.Context(), SnapshotDrainProbe{}), Input())
			name, code := dispatch.ClassifyOutcome(out, err)
			if slot == "" {
				t.Fatalf("engine skipped: %v", err)
			}
			if legacy {
				var recovery *executor.ExternalEffectRecoveryError
				if name != "escalated" || code != 3 || !errors.As(err, &recovery) || recovery.Evidence.ErrorClass != executor.ExternalEffectErrorCommitTargetAbsent || recovery.Evidence.Reason != "attribution_unavailable" || !strings.Contains(err.Error(), "EXTERNAL_EFFECT_RECOVERY_REQUIRED") {
					t.Fatalf("control %s: %v", name, err)
				}
				return
			}
			if mode == "local_workflow" && len(gates.inputs) != 2 {
				t.Fatalf("expected two workflow gates, got %d, err=%v", len(gates.inputs), err)
			}
			if _, err := os.Stat(accessed); !os.IsNotExist(err) {
				t.Error("private observer contacted shared remote")
			}
			if err != nil || name != "completed" || out.Result.RefName != branch || Git(t, root, "rev-parse", branch) != head {
				t.Fatalf("%s: %v", name, err)
			}
			if _, err := os.Lstat(slot); !os.IsNotExist(err) {
				t.Errorf("slot survives: %v", err)
			}
		})
	}
}

func TestAdhocPrivateStoreEffectiveConfigAndPushCredentials(t *testing.T) {
	root, _, _, a, d := New(t, false)
	Git(t, root, "remote", "add", "origin", "https://source-canary.invalid")
	Git(t, root, "config", "url.https://source-canary.invalid/.insteadOf", "source-canary:")
	Git(t, root, "config", "credential.helper", "source-canary")
	Git(t, root, "config", "remote.origin.pushurl", "https://source-canary.invalid/push")
	global := filepath.Join(t.TempDir(), "gitconfig")
	Git(t, root, "config", "--file", global, "credential.helper", "global-canary")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "counted-canary")
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GITLAB_TOKEN", "GIT_TOKEN", "GIT_ASKPASS", "SSH_AUTH_SOCK", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GL_TOKEN", "GITEA_TOKEN", "BITBUCKET_ACCESS_TOKEN", "BITBUCKET_APP_PASSWORD", "SSH_ASKPASS"} {
		t.Setenv(k, "source-canary")
	}
	marker := filepath.Join(t.TempDir(), "environment")
	configurePrivateRemoteFixtureEngine(t, a, marker)
	ctx := execproc.WithProcessIdentityProbe(t.Context(), SnapshotDrainProbe{})
	out, err := dispatch.NewService(d).Dispatch(ctx, Input())
	checkPrivateRemoteFixtureComplete(t, out, err, marker, "source-canary")
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"global-canary", "counted-canary", "credential.helper=", "GIT_ASKPASS=", "GH_TOKEN=", "GITHUB_TOKEN=", "GIT_TOKEN=", "GITLAB_TOKEN=", filepath.Join(root, ".git", "config")} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("unexpected child input %s", forbidden)
		}
	}
	if !strings.Contains(string(data), "remote.origin.url=") || !strings.Contains(string(data), "/private.git") {
		t.Error("missing private config")
	}
}

func TestAdhocPrivateStoreConcurrentRuns(t *testing.T) {
	root, e, _, a, d := New(t, false)
	ctx, cancel := context.WithTimeout(execproc.WithProcessIdentityProbe(t.Context(), SnapshotDrainProbe{}), 90*time.Second)
	type arrival struct {
		store, branch string
		release       chan struct{}
	}
	entered := make(chan arrival, 2)
	finished := make(chan error, 2)
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) {
		return branchTestEngine(func(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
			store := Git(t, w.RootDir, "remote", "get-url", "origin")
			release := make(chan struct{})
			entered <- arrival{store, "refs/heads/weft/lease/" + w.ID, release}
			select {
			case <-release:
			case <-ctx.Done():
				return gate.StageOutput{}, ctx.Err()
			}
			if err := os.WriteFile(filepath.Join(w.RootDir, "result.txt"), []byte(w.ID+"\n"), 0600); err != nil {
				return gate.StageOutput{}, err
			}
			return e.Execute(ctx, l, w)
		}), nil
	}
	svc := dispatch.NewService(d)
	var group sync.WaitGroup
	defer group.Wait()
	defer cancel()
	// First admission enrolls the fixture. Start the second dispatch with
	// the first engine held inside its observation window.
	arrivals := make([]arrival, 2)
	for i, key := range []string{"one", "two"} {
		group.Go(func() {
			in := Input()
			in.AdmissionKey = key
			out, err := svc.Dispatch(ctx, in)
			if name, _ := dispatch.ClassifyOutcome(out, err); name != "completed" {
				finished <- fmt.Errorf("%s: %v", name, err)
				return
			}
			finished <- nil
		})
		select {
		case err := <-finished:
			t.Fatalf("dispatch finished before overlap: %v", err)
		case arrivals[i] = <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if arrivals[0].store == arrivals[1].store || arrivals[0].branch == arrivals[1].branch {
		t.Fatal("shared allocation")
	}
	for _, entry := range arrivals {
		if _, err := os.Stat(filepath.Join(entry.store, "HEAD")); err != nil {
			t.Fatal(err)
		}
		close(entry.release)
		select {
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if _, err := os.Lstat(entry.store); !os.IsNotExist(err) {
			t.Error("private store survived")
		}
		if !strings.HasPrefix(Git(t, root, "show", entry.branch+":result.txt"), filepath.Base(entry.branch)) {
			t.Error("crossed results")
		}
	}
}

func TestAdhocPrivateStoreObserverStillEnforces(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "0")
	root, engine, _, a, deps := New(t, false)
	var store, tip, branch string
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) {
		return branchTestEngine(func(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
			store = Git(t, w.RootDir, "remote", "get-url", "origin")
			out, err := engine.Execute(ctx, l, w)
			if err == nil {
				branch = w.ManagedIdentity.Branch
				tip = Git(t, w.RootDir, "rev-parse", "HEAD")
				Git(t, w.RootDir, "push", "origin", "HEAD:refs/heads/unauthorized")
			}
			return out, err
		}), nil
	}
	out, err := dispatch.NewService(deps).Dispatch(execproc.WithProcessIdentityProbe(t.Context(), SnapshotDrainProbe{}), Input())
	var violation *executor.ExternalEffectViolationError
	name, _ := dispatch.ClassifyOutcome(out, err)
	if !errors.As(err, &violation) || name != "escalated" || tip == "" {
		t.Fatalf("private push outcome %s: %v", name, err)
	}
	if Git(t, store, "rev-parse", "refs/heads/unauthorized") != tip || Git(t, root, "rev-parse", branch) == tip {
		t.Fatal("unsettled tip escaped private storage")
	}
}

func TestAdhocPrivateStoreDeliveryFences(t *testing.T) {
	root, engine, _, a, deps := New(t, false)
	var competing, branch, tree string
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) {
		return branchTestEngine(func(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
			tree = w.RootDir
			branch = w.ManagedIdentity.Branch
			competing = Git(t, root, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "competing update")
			Git(t, root, "update-ref", branch, competing)
			return engine.Execute(ctx, l, w)
		}), nil
	}
	out, err := dispatch.NewService(deps).Dispatch(execproc.WithProcessIdentityProbe(t.Context(), SnapshotDrainProbe{}), Input())
	if name, _ := dispatch.ClassifyOutcome(out, err); err == nil || name == "completed" || competing == "" {
		t.Fatalf("competing update outcome %s: %v", name, err)
	}
	if Git(t, root, "rev-parse", branch) != competing || Git(t, tree, "rev-parse", "HEAD") == competing {
		t.Fatal("competing or private commit lost")
	}
}
