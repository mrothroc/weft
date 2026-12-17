//go:build darwin || linux

package dispatch_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
)

func identityFixture(t *testing.T, workflow bool) (string, dispatch.Deps) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	root, _, _, _, deps := adhocFixture(t, workflow)
	fixtureGit(t, root, "config", "user.name", "Machine Account")
	fixtureGit(t, root, "config", "user.email", "machine@example.invalid")
	fixtureGit(t, root, "config", "commit.gpgsign", "false")
	fixtureGit(t, root, "commit", "--allow-empty", "-qm", "control")
	checkCommitIdentity(t, root, "HEAD", "Machine Account", "machine@example.invalid")
	binary := filepath.Join(t.TempDir(), "pi")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
cat >/dev/null
printf 'fixture stage\n' >> result.txt
git commit -qam fixture
`+executortest.PiStreamScript(executortest.PiSuccess("fixture complete")))
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", pi.NewAdapterFactory(nil))
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	deps.Adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	return root, deps
}

func checkCommitIdentity(t *testing.T, root, head, name, email string) {
	t.Helper()
	got := fixtureGit(t, root, "show", "-s", "--format=%an%x00%ae%x00%cn%x00%ce", head)
	want := name + "\x00" + email + "\x00" + name + "\x00" + email
	if got != want {
		t.Errorf("commit %s author and committer = %q, want %q", head, got, want)
	}
}

func TestAdhocManagedCommitIdentity(t *testing.T) {
	for _, tc := range []struct{ caseName, name, email string }{
		{"configured", "Fixture Team", "team@example.invalid"},
		{"absent", "Weft Engine", "engine@weft.invalid"},
	} {
		t.Run(tc.caseName, func(t *testing.T) {
			root, deps := identityFixture(t, false)
			if tc.caseName == "configured" {
				if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{"managed.commit_identity":"Fixture Team <team@example.invalid>"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := fixtureGit(t, root, "rev-parse", "HEAD")
			ctx := execproc.WithProcessIdentityProbe(t.Context(), timeoutSnapshotDrainProbe{})
			out, err := dispatch.NewService(deps).Dispatch(ctx, adhocInput())
			requireAdhocPushRunComplete(t, out, err)
			head := out.Result.HeadCommit
			if !strings.HasPrefix(out.Result.RefName, "refs/heads/weft/lease/") ||
				fixtureGit(t, root, "rev-parse", out.Result.RefName) != head ||
				fixtureGit(t, root, "rev-parse", head+"^") != before ||
				fixtureGit(t, root, "rev-parse", "HEAD") != before ||
				fixtureGit(t, root, "show", head+":result.txt") != "fixture stage" {
				t.Fatal("unexpected retained result or modified source")
			}
			checkCommitIdentity(t, root, head, tc.name, tc.email)
		})
	}
}

func TestAdhocCommitIdentityOverrideAndReplay(t *testing.T) {
	root, deps := identityFixture(t, false)
	if err := config.WriteKey(root, config.CommitIdentityKey, "Project <project@example.invalid>"); err != nil {
		t.Fatal(err)
	}
	ctx := execproc.WithProcessIdentityProbe(t.Context(), timeoutSnapshotDrainProbe{})
	input := adhocInput()
	input.AdmissionKey = "one-run"
	id, err := config.ParseCommitIdentity("Override <override@example.invalid>")
	if err != nil {
		t.Fatal(err)
	}
	input.CommitIdentity = id
	svc := dispatch.NewService(deps)
	first, err := svc.Dispatch(ctx, input)
	requireAdhocPushRunComplete(t, first, err)
	checkCommitIdentity(t, root, first.Result.HeadCommit, id.Name(), id.Email())
	replay, err := svc.Dispatch(ctx, input)
	if !errors.Is(err, dispatch.ErrDispatchReplay) || replay.RunID != first.RunID {
		t.Fatalf("replay %v: %v", replay, err)
	}
	input.CommitIdentity = config.DefaultCommitIdentity()
	if _, err := svc.Dispatch(ctx, input); !errors.Is(err, admissionstore.ErrConflict) {
		t.Fatalf("changed override should conflict: %v", err)
	}
	next, err := svc.Dispatch(ctx, adhocInput())
	requireAdhocPushRunComplete(t, next, err)
	checkCommitIdentity(t, root, next.Result.HeadCommit, "Project", "project@example.invalid")
	if got := fixtureGit(t, root, "config", "user.name"); got != "Machine Account" {
		t.Fatalf("changed repository identity: %q", got)
	}
}

func TestAdhocCommitIdentityRefusedBeforeEffects(t *testing.T) {
	root, engine, _, _, deps := adhocFixture(t, false)
	if err := os.WriteFile(config.FilePath(root), []byte(`{"managed.commit_identity":null}`), 0600); err != nil {
		t.Fatal(err)
	}
	svc := dispatch.NewService(deps)
	for _, placement := range []string{"adhoc", "pool", "named"} {
		input := adhocInput()
		input.Placement = placement
		input.CommitIdentity = config.DefaultCommitIdentity()
		_, err := svc.Dispatch(t.Context(), input)
		if err == nil || !strings.Contains(err.Error(), "commit_identity") {
			t.Fatalf("placement %s missing refusal: %v", placement, err)
		}
	}
	if len(engine.roots) != 0 || leaseRefs(t, root) != "" || admissionRowCount(t, root) != 0 {
		t.Fatal("invalid identity reached admission or launch")
	}
}

// Two prepared workflows share the registry. A later config change must not
// change either stage's identity or leak a dispatch override into its sibling.
func TestAdhocCommitIdentityPerRun(t *testing.T) {
	// Keep enrollment stores independent. The two runs share only the engine
	// registry so source reservation contention cannot mask an identity leak.
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	root, deps := identityFixture(t, true)
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	other, _, _, _, sibling := adhocFixture(t, true)
	sibling.Adhoc.EngineFactory = deps.Adhoc.EngineFactory
	roots := [...]string{root, other}
	ctx := execproc.WithProcessIdentityProbe(t.Context(), timeoutSnapshotDrainProbe{})
	const project = "Team A <a@example.invalid>"
	if err := config.WriteKey(root, config.CommitIdentityKey, project); err != nil {
		t.Fatal(err)
	}
	var runs [2]struct {
		prepared *dispatch.PreparedDispatch
		out      dispatch.DispatchOutcome
		err      error
	}
	override, err := config.ParseCommitIdentity("Team B <b@example.invalid>")
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range [...]dispatch.Deps{deps, sibling} {
		svc := dispatch.NewService(d)
		input := adhocInput()
		if i == 1 {
			input.CommitIdentity = override
		}
		p, err := svc.PrepareDispatch(ctx, input, dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		defer p.FinalizeSession(ctx)
		runs[i].prepared = p
	}
	if err := config.WriteKey(root, config.CommitIdentityKey, "Changed <other@example.invalid>"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range runs {
		wg.Go(func() { runs[i].out, runs[i].err = runs[i].prepared.Submit(ctx) })
	}
	wg.Wait()
	for i, run := range runs {
		requireAdhocPushRunComplete(t, run.out, run.err)
		name, email := "Team A", "a@example.invalid"
		if i == 1 {
			name, email = override.Name(), override.Email()
		}
		ref := run.out.Result
		commits := strings.Fields(fixtureGit(t, roots[i], "rev-list", ref.BaseCommit+".."+ref.HeadCommit))
		if len(commits) != 2 {
			t.Fatalf("expected two committed stages: %v", commits)
		}
		for _, sha := range commits {
			checkCommitIdentity(t, roots[i], sha, name, email)
		}
	}
}
