//go:build darwin || linux

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

func assertSnapshotTestSourceUnchanged(t *testing.T) {
	t.Helper()
	read := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"--no-optional-locks"}, args...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	head, status := read("rev-parse", "HEAD"), read("status", "--porcelain=v1", "--untracked-files=all")
	t.Cleanup(func() {
		if read("rev-parse", "HEAD") != head || read("status", "--porcelain=v1", "--untracked-files=all") != status {
			t.Error("source checkout changed during fixture")
		}
	})
}

type timeoutSnapshotSink struct {
	executor.EventSink
	observe func(executor.RunEvent)
}

func (s timeoutSnapshotSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	s.observe(event)
	return s.EventSink.Deliver(ctx, event)
}

func TestAdhocTimeoutSnapshotsEligibleWorkBeforeDisposition(t *testing.T) {
	testAdhocTimeoutSnapshot(t, "published", false)
}

func TestAdhocTimeoutUnprovenDrainKeepsWorkspace(t *testing.T) {
	testAdhocTimeoutSnapshot(t, "drain_unproven", false)
}

func TestAdhocTimeoutCleanWorkspaceMakesNoSnapshot(t *testing.T) {
	testAdhocTimeoutSnapshot(t, "clean", false)
}

func TestAdhocTimeoutSnapshotDeadlineKeepsWorkspace(t *testing.T) {
	testAdhocTimeoutSnapshot(t, "capture_failed", false)
}

func TestAdhocTimeoutSnapshotRefRaceKeepsWorkspace(t *testing.T) {
	testAdhocTimeoutSnapshot(t, "publication_unconfirmed", false)
}

func TestAdhocWorkflowTimeoutSnapshotsEligibleWork(t *testing.T) {
	testAdhocTimeoutSnapshot(t, "published", true)
}

func testAdhocTimeoutSnapshot(t *testing.T, want string, workflow bool) {
	t.Helper()
	assertSnapshotTestSourceUnchanged(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	var deps dispatch.Deps
	var root string
	input := adhocInput()
	if workflow {
		var policy *rangeTaskPolicy
		deps, _, policy = rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
		root = policy.root
		input = dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{
			TaskID: "item", Executor: "fixture", Workflow: "opaque-baseline",
		}}
	} else {
		root, _, _, _, deps = adhocFixture(t, false)
	}
	adhoc := deps.Adhoc
	ignore := filepath.Join(root, ".gitignore")
	f, err := os.OpenFile(ignore, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("\nsnapshot-ignored\n")
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", ".gitignore")
	fixtureGit(t, root, "commit", "-qm", "fixture ignores")
	base := fixtureGit(t, root, "rev-parse", "HEAD")
	ready, source := executortest.ReadinessTimeout(t)
	binary := filepath.Join(t.TempDir(), "engine")
	common := fixtureGit(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := `#!/bin/sh
set -eu
[ "$(pwd -P)" != ` + quote(root) + ` ]
[ "$(git rev-parse --path-format=absolute --git-common-dir)" = ` + quote(common) + ` ]
case "$(git symbolic-ref HEAD)" in refs/heads/weft/lease/*) ;; *) exit 97 ;; esac
`
	if want != "clean" {
		script += `printf 'engine content\n' > result.txt
git add result.txt
printf 'working copy\n' >> result.txt
rm source.txt
printf 'new test\n' > new.txt
printf 'ignored\n' > snapshot-ignored
mkdir -p .weft .pig-work
printf 'private\n' > .weft/engine.log
printf 'private\n' > .pig-work/log
`
	}
	executortest.WriteFakeEngine(t, binary, script+ready)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", stdio.NewFactory())
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	var competing string
	if want == "publication_unconfirmed" {
		competing = installTimeoutSnapshotRefRace(t, root, base)
	}
	var writeDeadline <-chan struct{}
	if want == "capture_failed" {
		writeDeadline = installTimeoutSnapshotWriteDeadline(t)
	}
	var steps []string
	var retained string
	var terminal json.RawMessage
	adhoc.WrapSink = func(s executor.EventSink) executor.EventSink {
		return timeoutSnapshotSink{s, func(event executor.RunEvent) {
			switch event.Kind {
			case "gate_evaluation":
				t.Error("timed-out attempt evaluated a gate")
			case "terminal_outcome":
				steps = append(steps, "terminal")
				terminal = event.Payload
				if want == "published" && fixtureGit(t, root, "for-each-ref", "--format=%(objectname)", "refs/heads/weft/lease") == base {
					t.Error("terminal delivery began before the snapshot moved the ref")
				}
			case "workspace_disposition":
				var p struct {
					Workspace *executor.Workspace
					Value     string
				}
				if err := json.Unmarshal(event.Payload, &p); err != nil {
					t.Error(err)
				}
				if p.Value == executor.WorktreeInspectionOnly && p.Workspace != nil {
					retained = p.Workspace.RootDir
					steps = append(steps, "disposition")
				}
			}
		}}
	}
	parent, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ctx := execproc.WithTimeoutSource(parent, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		switch arm.Owner {
		case "launch-attempt":
			return source(arm.Duration)
		case "uncommitted-snapshot":
			steps = append(steps, "snapshot")
			return writeDeadline
		}
		return nil
	})
	var probe execproc.ProcessIdentityProbe = timeoutSnapshotDrainProbe{}
	if want == "drain_unproven" {
		probe = publicationDrainProbe{}
	}
	ctx = execproc.WithProcessIdentityProbe(ctx, probe)
	prepared, err := dispatch.NewService(deps).PrepareDispatch(ctx, input, dispatch.ConfigSnapshot{ExecutionTimeout: 250 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	out, runErr := prepared.Submit(ctx)
	select {
	case <-source(0):
	default:
		t.Fatalf("fixture engine exited before signaling readiness: %v", runErr)
	}
	if want == "clean" {
		if ref := fixtureGit(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease"); ref != "" ||
			out.Result != nil || out.SnapshotStatus != executor.SnapshotClean || !errors.Is(runErr, executor.ErrExecutionTimeout) {
			t.Fatalf("clean failed timeout did not dispose of the unmoved branch: %q / %+v / %v", ref, out, runErr)
		}
		return
	}
	if out.Result == nil || out.Observation == nil {
		t.Fatalf("timeout lost its retained result: %+v, %v", out, runErr)
	}
	head := fixtureGit(t, root, "rev-parse", out.Result.RefName)
	if want == "published" && head == base {
		if data, err := os.ReadFile(filepath.Join(retained, "new.txt")); err != nil || string(data) != "new test\n" {
			t.Fatalf("baseline did not write the recovery-only material: %q %v, %v", data, err, runErr)
		}
		t.Fatalf("timeout lost uncommitted branch work: branch still at base %s, workspace=%q, outcome error=%v", base, retained, runErr)
	}
	if retained == "" {
		t.Fatalf("timeout must keep the workspace: %v", runErr)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if want != "published" {
		if want == "capture_failed" && (!out.SnapshotDeadline || !strings.Contains(dispatch.DiagnoseAdhoc(out, runErr).NextStep, "Recover the engine files")) {
			t.Fatalf("snapshot deadline omitted actionable recovery: %s / %v", raw, runErr)
		}
		expectedHead := base
		if competing != "" {
			expectedHead = competing
		}
		if head != expectedHead || !strings.Contains(string(raw), `"snapshot_status":"`+want+`"`) {
			t.Fatalf("wrong snapshot refusal: got %s want %s, expected status %s in %s, err=%v", head, expectedHead, want, raw, runErr)
		}
		if want == "drain_unproven" {
			if strings.Contains(strings.Join(steps, ","), "snapshot") || !strings.Contains(string(terminal), `"snapshot_status":"drain_unproven"`) {
				t.Fatalf("missing drain retention or attempted snapshot: steps=%v terminal=%s", steps, terminal)
			}
			db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var phase string
			if err := db.QueryRow("SELECT phase FROM adhoc_execution_drains").Scan(&phase); err != nil || phase != "unknown" {
				t.Fatalf("drain phase = %q, %v", phase, err)
			}
		}
		return
	}
	if !strings.Contains(string(raw), `"reason":"uncommitted_snapshot"`) {
		t.Errorf("published snapshot lacks its branch retention reason: %s", raw)
	}
	if got := strings.Join(steps, ","); got != "snapshot,terminal,disposition" {
		t.Fatalf("snapshot order = %s", got)
	}
	status, exit := dispatch.ClassifyOutcome(out, runErr)
	if status != "execution_timeout" || exit != 5 || !errors.Is(runErr, executor.ErrExecutionTimeout) ||
		!out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportFail {
		t.Fatalf("snapshot changed terminal: %s %d, %+v, %v", status, exit, out.Observation.Terminal, runErr)
	}
	if head != out.Result.HeadCommit || fixtureGit(t, root, "rev-list", "--parents", "-n", "1", head) != head+" "+base ||
		!strings.Contains(fixtureGit(t, root, "show", "-s", "--format=%B", head), "\nWeft-Result-Kind: uncommitted_snapshot/v1") ||
		!strings.Contains(string(raw), `"result_kind":"uncommitted_snapshot"`) {
		t.Fatalf("missing retained marked snapshot: head=%s outcome=%s", head, raw)
	}
	if names := fixtureGit(t, root, "diff", "--name-only", base, head); names != "new.txt\nresult.txt\nsource.txt" {
		t.Fatalf("snapshot paths = %q", names)
	}
	if got := fixtureGit(t, root, "show", head+":result.txt"); got != "engine content\nworking copy" {
		t.Fatalf("snapshot did not take working bytes: %q", got)
	}
	if got := fixtureGit(t, retained, "show", ":result.txt"); got != "engine content" {
		t.Fatalf("snapshot changed the real index: %q", got)
	}
	record, err := os.ReadFile(filepath.Join(filepath.Dir(retained), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored executor.WorktreeRecord
	if err := json.Unmarshal(record, &stored); err != nil || stored.ExternalEffect == nil ||
		stored.ExternalEffect.Status != "unchanged" || stored.ExternalEffect.Ordinal != 1 {
		t.Fatalf("snapshot did not preserve settled external-effect evidence: %+v, %v", stored.ExternalEffect, err)
	}
	inspection, err := adhoclease.InspectTerminal(t.Context(), filepath.Join(root, ".weft", "daemon.db"), out.RunID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(inspection)
	if err != nil || !strings.Contains(string(data), head) {
		t.Fatalf("reopened journal omitted snapshot %s: %s %v", head, data, err)
	}
}

func installTimeoutSnapshotRefRace(t *testing.T, root, base string) string {
	t.Helper()
	competing := fixtureGit(t, root, "commit-tree", base+"^{tree}", "-p", base, "-m", "competing ref")
	installTimeoutSnapshotGitShim(t, func(git string) string {
		return `previous=''
for arg do
  if [ "$previous" = '--no-deref' ]; then
    case "$arg" in
      refs/heads/weft/lease/*) '` + git + `' -C '` + root + `' update-ref "$arg" '` + competing + `' || exit ;;
    esac
  fi
  previous="$arg"
done
`
	})
	return competing
}

func installTimeoutSnapshotWriteDeadline(t *testing.T) <-chan struct{} {
	t.Helper()
	ready, deadline := executortest.ReadinessTimeout(t)
	installTimeoutSnapshotGitShim(t, func(string) string {
		return `case " $* " in
	*' hash-object -w --no-filters --stdin ') ` + ready + ` ;;
esac
`
	})
	return deadline(0)
}

func installTimeoutSnapshotGitShim(t *testing.T, body func(string) string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	executortest.WriteFakeExecutable(t, filepath.Join(dir, "git"), "#!/bin/sh\n"+body(git)+"exec '"+git+"' \"$@\"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

type timeoutSnapshotDrainProbe struct{}

func (timeoutSnapshotDrainProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "snapshot fixture"}, nil
}

func (timeoutSnapshotDrainProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return nil, errors.New("fixture census lacks leader")
	}
	err := syscall.Kill(scope.Leader.PID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []execproc.ProcessIdentity{scope.Leader}, nil
}
