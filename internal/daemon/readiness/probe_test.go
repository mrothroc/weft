package readiness

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %v %s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

type fixture struct {
	Probe
	a, d, tip string
	params    daemonproto.ReconcilePrerequisitesParams
	calls     []string
	before    func(string)
}

func setup(t *testing.T) *fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{Probe: Probe{Upstream: root + "/source", Mirror: root + "/private.git", Clone: root + "/clone"}}
	f.params = daemonproto.ReconcilePrerequisitesParams{Identity: reconcile.Identity{Entity: entity.Ref{Kind: "group", ID: "1"}, Revision: "rev", DefinitionSHA256: strings.Repeat("a", 64)}, Subject: entity.Ref{Kind: "member", ID: "2"}, ObserveOnly: true}
	f.AcquireRunGuard = func(_ context.Context, clone string) (RunGuard, error) {
		return RunGuard{Clone: clone, Drained: true, Release: func() error { return nil }}, nil
	}
	f.run = func(ctx context.Context, s execproc.Spec) execproc.Result {
		for _, op := range []string{"fetch", "merge", "merge-base", "ls-remote", "rev-list"} {
			if slices.Contains(s.Args, op) {
				f.calls = append(f.calls, op)
				if f.before != nil {
					f.before(op)
				}
			}
		}
		return execproc.Run(ctx, s)
	}
	git(t, root, "init", "-q", "-b", "trunk", f.Upstream)
	git(t, f.Upstream, "commit", "--allow-empty", "-qm", "a")
	f.a = git(t, f.Upstream, "rev-parse", "HEAD")
	git(t, root, "clone", "-q", "--mirror", "--no-local", f.Upstream, f.Mirror)
	git(t, root, "clone", "-q", "--no-local", f.Mirror, f.Clone)
	git(t, f.Clone, "switch", "-qc", "delivery")
	git(t, f.Clone, "commit", "--allow-empty", "-qm", "delivery")
	f.d = git(t, f.Clone, "rev-parse", "HEAD")
	git(t, f.Clone, "switch", "-q", "trunk")
	git(t, f.Upstream, "commit", "--allow-empty", "-qm", "tip")
	f.tip = git(t, f.Upstream, "rev-parse", "HEAD")
	return f
}

func (f *fixture) check(t *testing.T, want Verdict, heads ...string) Result {
	t.Helper()
	entries := []daemonproto.PrerequisiteEvidence{}
	for i, h := range heads {
		entries = append(entries, daemonproto.PrerequisiteEvidence{Subject: entity.Ref{Kind: "member", ID: string(rune('a' + i))}, DeliveredCommit: h, Missing: h == ""})
	}
	raw, err := json.Marshal(daemonproto.ReconcilePrerequisitesResult{ReconcilePrerequisitesParams: f.params, Prerequisites: entries})
	if err != nil {
		t.Fatal(err)
	}
	got := f.Check(t.Context(), f.params, raw)
	if got.Verdict != want || (got.Proof != nil) != (want == Ready) {
		t.Fatalf("got %+v want %s calls %v", got, want, f.calls)
	}
	if p := got.Proof; p != nil && (p.StartCommit != f.tip || p.Subject != f.params.Subject || p.Prerequisites == nil || !slices.Equal(p.Prerequisites, entries)) {
		t.Fatalf("bad proof %+v", p)
	}
	return got
}

func TestProbeAncestorReady(t *testing.T) {
	f := setup(t)
	f.check(t, Ready, f.a, f.tip, f.a)
	for _, r := range []string{f.Clone, f.Mirror} {
		if git(t, r, "rev-parse", "HEAD") != f.tip {
			t.Fatal("stale", r)
		}
	}
	f.check(t, Ready)
}

func TestProbeNonAncestorWaitsForMerge(t *testing.T) {
	f := setup(t)
	if f.check(t, WaitingForMerge, f.a, f.d).Blocker.ID != "b" {
		t.Fatal("wrong blocker")
	}
	git(t, f.Upstream, "fetch", f.Clone, "delivery")
	git(t, f.Upstream, "merge", "--no-ff", "-m", "integrate", "FETCH_HEAD")
	f.tip = git(t, f.Upstream, "rev-parse", "HEAD")
	f.check(t, Ready, f.d)
}

func TestProbeMissingEvidenceUnproven(t *testing.T) {
	f := setup(t)
	f.check(t, IntegrationUnproven, "")
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
	f.check(t, IntegrationUnproven, f.d, strings.Repeat("f", 40))
}

func TestProbeShallowCloneUnproven(t *testing.T) {
	f := setup(t)
	f.Clone += "2"
	git(t, f.Upstream, "clone", "--depth=1", "file://"+f.Mirror, f.Clone)
	if git(t, f.Clone, "rev-parse", "--is-shallow-repository") != "true" {
		t.Fatal("not shallow")
	}
	f.check(t, IntegrationUnproven, f.a)
}

func TestProbeReplaceRefUnproven(t *testing.T) {
	f := setup(t)
	git(t, f.Clone, "replace", "--graft", f.a, f.d)
	git(t, f.Clone, "pack-refs", "--all")
	git(t, f.Clone, "merge-base", "--is-ancestor", f.d, f.a)
	f.check(t, IntegrationUnproven, f.d)
	git(t, f.Clone, "replace", "-d", f.a)
	f.check(t, WaitingForMerge, f.d)
}

func TestProbeGraftsUnproven(t *testing.T) {
	f := setup(t)
	if err := os.WriteFile(f.Clone+"/.git/info/grafts", []byte(f.a+" "+f.d+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.check(t, IntegrationUnproven, f.a)
}

func TestProbeGitFailureUnproven(t *testing.T) {
	f := setup(t)
	f.before = func(op string) {
		if op == "fetch" {
			if err := os.Rename(f.Upstream, f.Upstream+"-gone"); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.check(t, IntegrationUnproven, f.a)
	if !slices.Contains(f.calls, "fetch") {
		t.Fatal(f.calls)
	}
}

func TestProbePostRefreshDisagreementUnproven(t *testing.T) {
	for _, which := range []string{"tip", "mirror", "clone"} {
		t.Run(which, func(t *testing.T) {
			f := setup(t)
			changed := false
			f.before = func(op string) {
				if op != "ls-remote" || !slices.Contains(f.calls, "merge") || changed {
					return
				}
				changed = true
				switch which {
				case "tip":
					git(t, f.Upstream, "commit", "--allow-empty", "-qm", "move")
				case "mirror":
					git(t, f.Mirror, "update-ref", "refs/heads/trunk", f.a, f.tip)
				case "clone":
					git(t, f.Clone, "commit", "--allow-empty", "-qm", "move")
				}
			}
			f.check(t, IntegrationUnproven, f.a)
			if !changed {
				t.Fatal("missed post-refresh check")
			}
		})
	}
}
