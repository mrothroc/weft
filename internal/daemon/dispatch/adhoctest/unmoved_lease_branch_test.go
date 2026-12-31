//go:build darwin || linux

package adhoctest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

func TestAdhocFailedLeaseBranchDisposition(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason string
	}{
		{name: "unmoved"},
		{name: "moved", script: "printf work > result.txt; git add result.txt; git commit -qm moved", reason: "unmoved_branch_head_moved"},
		{name: "rewound", script: "printf work > result.txt; git add result.txt; git commit -qm moved; git reset --hard HEAD^", reason: "unmoved_branch_head_moved"},
		{name: "detached_commit", script: "lease_ref=$(git symbolic-ref --short HEAD); git checkout --detach -q; printf work > result.txt; git add result.txt; git commit -qm detached; git checkout -q \"$lease_ref\"", reason: "unmoved_branch_head_moved"},
		{name: "dirty", script: "printf staged > result.txt; git add result.txt; printf working > result.txt; printf untracked > untracked.txt", reason: "unmoved_branch_checkout_changed"},
		{name: "ignored", script: "mkdir -p .weft; printf ignored > .weft/daemon.db", reason: "unmoved_branch_checkout_changed"},
		{name: "unknown_drain", reason: "unmoved_branch_drain_unproven"},
		{name: "missing_drain", reason: "unmoved_branch_drain_unproven"},
		{name: "captured_result", reason: "unmoved_branch_delivery_observed"},
		{name: "marker_error", reason: "unmoved_branch_snapshot_unknown"},
		{name: "ref_race", reason: "unmoved_branch_ref_changed"},
		{name: "refused_terminal", reason: "unmoved_branch_disposition_blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertSnapshotTestSourceUnchanged(t)
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
				t.Setenv(key, "")
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			scratch := t.TempDir()
			t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(scratch, "runtime"))
			root, _, _, adhoc, deps := New(t, false)
			t.Setenv("WEFT_BRANCH_FIXTURE_SOURCE", root)
			common := Git(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
			quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
			base := Git(t, root, "rev-parse", "HEAD")
			raceOID := ""
			hit := filepath.Join(scratch, "shim-hit")
			t.Setenv("WEFT_BRANCH_FIXTURE_HIT", hit)
			switch tc.name {
			case "ref_race":
				raceOID = Git(t, root, "commit-tree", base+"^{tree}", "-p", base, "-m", "competing tip")
				t.Setenv("WEFT_BRANCH_FIXTURE_RACE", raceOID)
				InstallGitShim(t, func(git string) string {
					return `last=''
for arg do
  if [ "$last" = "-d" ]; then
    case "$arg" in
    refs/heads/weft/lease/*)
      '` + git + `' -C "$WEFT_BRANCH_FIXTURE_SOURCE" update-ref "$arg" "$WEFT_BRANCH_FIXTURE_RACE" || exit
      printf hit > "$WEFT_BRANCH_FIXTURE_HIT"
      ;;
    esac
  fi
  last="$arg"
done
`
				})
			case "marker_error":
				InstallGitShim(t, func(string) string {
					return `for arg do
  if [ "$arg" = '--format=%(refname)%00%(objectname)%00%(symref)' ]; then
    printf hit > "$WEFT_BRANCH_FIXTURE_HIT"
    exit 1
  fi
done
`
				})
			}
			binary := filepath.Join(scratch, "engine")
			executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
[ "$(pwd -P)" != `+quote(root)+` ]
[ "$(git rev-parse --path-format=absolute --git-common-dir)" != `+quote(common)+` ]
case "$(git symbolic-ref HEAD)" in refs/heads/weft/lease/*) ;; *) exit 97 ;; esac
test -n "$GIT_AUTHOR_NAME"
`+tc.script+"\nexit 42\n")
			registry := iexecutor.NewExecutorRegistry()
			registry.RegisterAdapter("fixture", stdio.NewFactory())
			if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
				t.Fatal(err)
			}
			adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
			switch tc.name {
			case "missing_drain":
				adhoc.EngineFactory = func(string) (executor.RuntimeEngine, error) {
					return branchTestEngine(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
						return gate.StageOutput{}, &executor.ExecutionFailureError{Reason: "ENGINE_CRASH", Message: "fixture has no process evidence"}
					}), nil
				}
			case "captured_result":
				factory := adhoc.EngineFactory
				adhoc.EngineFactory = func(name string) (executor.RuntimeEngine, error) {
					engine, err := factory(name)
					if err != nil {
						return nil, err
					}
					return branchTestEngine(func(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
						out, engineErr := engine.Execute(ctx, lease, ws)
						if _, err := executor.CaptureWorkspaceResult(ctx, ws, lease.Run.Lease); err != nil {
							t.Errorf("fixture could not capture a result: %v", err)
						}
						return out, engineErr
					}), nil
				}
			}
			var ref, tip, tree string
			var terminal int
			adhoc.WrapSink = func(s executor.EventSink) executor.EventSink {
				return branchDispositionTestSink{s, func(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
					if event.Kind != "terminal_outcome" {
						return s.Deliver(ctx, event)
					}
					terminal++
					ref = Git(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease")
					if ref == "" {
						t.Error("lease ref disappeared before terminal delivery")
						return executor.EventReceipt{}, errors.New("fixture observed a missing lease ref")
					}
					tip = Git(t, root, "rev-parse", ref)
					layout, err := adhoc.RuntimeInputs.Layout()
					if err != nil {
						return executor.EventReceipt{}, err
					}
					entries, err := executor.InspectManagedWorktrees(ctx, layout.Workspaces(), root)
					if err != nil || len(entries) != 1 {
						return executor.EventReceipt{}, errors.New("missing managed slot")
					}
					tree = entries[0].RootDir
					if _, err := os.Stat(filepath.Join(filepath.Dir(tree), "private.git", "HEAD")); err != nil {
						t.Errorf("private store missing before settlement: %v", err)
					}
					if tc.name == "refused_terminal" {
						return executor.EventReceipt{}, errors.New("fixture refused terminal")
					}
					return s.Deliver(ctx, event)
				}}
			}
			var probe execproc.ProcessIdentityProbe = SnapshotDrainProbe{}
			if tc.name == "unknown_drain" {
				probe = publicationDrainProbe{}
			}
			ctx := execproc.WithProcessIdentityProbe(t.Context(), probe)
			out, runErr := dispatch.NewService(deps).Dispatch(ctx, Input())
			if runErr == nil || out.Observation == nil || terminal != 1 ||
				out.Observation.Terminal.Confirmed != (tc.name != "refused_terminal") || tree == "" {
				t.Fatalf("expected a managed Fail receipt: %+v / %v, reports=%d tree=%q", out.Observation, runErr, terminal, tree)
			}
			if (tc.name == "moved") != (tip != base) {
				t.Fatalf("fixture tip at delivery = %s, base = %s", tip, base)
			}
			finalTip := Git(t, root, "for-each-ref", "--format=%(objectname)", ref)
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var projected struct {
				Branch struct {
					State  string `json:"state"`
					Reason string `json:"reason"`
				} `json:"lease_branch_disposition"`
			}
			if err := json.Unmarshal(raw, &projected); err != nil {
				t.Fatal(err)
			}
			if tc.reason == "" {
				if finalTip != "" || out.Result != nil || projected.Branch.State != "removed" {
					t.Fatalf("failed run still exposes its unmoved lease branch: tip=%q result=%+v disposition=%+v", finalTip, out.Result, projected.Branch)
				}
				if _, err := os.Lstat(filepath.Dir(tree)); !os.IsNotExist(err) {
					t.Fatalf("clean lease checkout survives: %v", err)
				}
				return
			}
			if tc.name == "ref_race" || tc.name == "marker_error" {
				if _, err := os.Stat(hit); err != nil {
					t.Errorf("git shim did not intercept %s: %v", tc.name, err)
				}
			}
			if raceOID != "" {
				tip = raceOID
			}
			if finalTip != tip || projected.Branch.Reason != tc.reason {
				t.Errorf("wanted retained tip %s and reason %s, got %s / %+v", tip, tc.reason, finalTip, projected.Branch)
			}
			if tc.name != "refused_terminal" {
				record, err := os.ReadFile(filepath.Join(filepath.Dir(tree), "record.json"))
				if err != nil || !strings.Contains(string(record), `"lease_branch_retention_reason": "`+tc.reason+`"`) {
					t.Errorf("retention reason missing from managed record: %s / %v", record, err)
				}
			}
			if tc.name != "ref_race" {
				if _, err := os.Stat(tree); err != nil {
					t.Errorf("retained worktree lost: %v", err)
				}
			}
			if tc.name == "dirty" {
				if got := Git(t, tree, "show", ":result.txt"); got != "staged" {
					t.Errorf("index content = %q", got)
				}
				for name, want := range map[string]string{"result.txt": "working", "untracked.txt": "untracked"} {
					content, err := os.ReadFile(filepath.Join(tree, name))
					if err != nil || string(content) != want {
						t.Errorf("retained contents for %s = %q / %v", name, content, err)
					}
				}
			}
		})
	}
}

type branchTestEngine func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error)

func (e branchTestEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	return e(ctx, lease, ws)
}

type branchDispositionTestSink struct {
	executor.EventSink
	deliver func(context.Context, executor.RunEvent) (executor.EventReceipt, error)
}

func (s branchDispositionTestSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	return s.deliver(ctx, event)
}
