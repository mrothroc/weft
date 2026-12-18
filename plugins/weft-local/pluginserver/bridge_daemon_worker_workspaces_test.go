package pluginserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type workspacePruneFixture struct {
	source, base, runtime string
	store                 *sqlite.SQLiteStore
	plugin                *weftlocal.Plugin
}

func pruneGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
func newWorkspacePruneFixture(t *testing.T) *workspacePruneFixture {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("worktree serialization requires unix")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	source := filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(filepath.Join(source, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, ".weft", "tracked.txt"), []byte("tracked"), 0600); err != nil {
		t.Fatal(err)
	}
	pruneGit(t, source, "init", "-q")
	pruneGit(t, source, "add", ".")
	pruneGit(t, source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial")
	var err error
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	s, err := sqlite.New(filepath.Join(t.TempDir(), "queue.db"), source, false)
	if err != nil {
		t.Fatal(err)
	}
	// Capture after HOME/WEFT_HOME/WEFT_RUNTIME_DIR are set so every
	// fixture-built plugin has the same production-shaped runtime inputs the real
	// composition root passes; otherwise the worker resolves HOME "" and its
	// startup/periodic prune cannot run.
	p, err := weftlocal.New("", weftlocal.WithStore(s), weftlocal.WithProjectRoot(source), weftlocal.WithRuntimeInputs(runtimepath.Capture()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	layout := runtimeLayoutForTest(t, home)
	return &workspacePruneFixture{source: source, runtime: layout.Root, base: layout.Workspaces(), store: s, plugin: p}
}
func (f *workspacePruneFixture) acquire(t *testing.T, ref executor.LeaseRef, state, disposition string, taskIDs ...string) *executor.Workspace {
	t.Helper()
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, SourceRoot: f.source, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC().Add(-time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	taskID := "task-" + ref.Token
	if len(taskIDs) != 0 {
		taskID = taskIDs[0]
	}
	runID := "fixture-run"
	if len(taskIDs) > 1 {
		runID = taskIDs[1]
	}
	ws, err := p.Provision(context.Background(), executor.ProvisionOpts{RunID: runID, TaskID: taskID, Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(ws.RootDir), "record.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err = json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	// Model the durable snapshot at the crash point, including the interval
	// after Git add but before the allocating record is published.
	record.State = state
	record.RecoveryDisposition = disposition
	data, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return ws
}
func (f *workspacePruneFixture) start(t *testing.T) {
	t.Helper()
	f.composeRuntimeInputs()
	b, err := newTestDaemonWorkerBackend(f.plugin)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(daemonproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "pruner", Labels: map[string]string{coreworker.ProjectRootLabel: f.source}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.handleRegister(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
}
func (f *workspacePruneFixture) reportPath() string {
	return filepath.Join(f.runtime, "worktree-prune-reports", fmtHash(f.source)+".json")
}
func fmtHash(value string) string {
	sum := sha256.Sum256([]byte(filepath.ToSlash(value)))
	return fmt.Sprintf("%x", sum)
}

// composeRuntimeInputs re-captures the process environment for callers that
// change HOME or WEFT_RUNTIME_DIR after the fixture (and plugin) was built, such
// as the runtime-override and runtime-inside-repository tests.
func (f *workspacePruneFixture) composeRuntimeInputs() {
	weftlocal.WithRuntimeInputs(runtimepath.Capture())(f.plugin)
}
func requirePruneRoot(t *testing.T, ws *executor.Workspace, exists bool) {
	t.Helper()
	_, err := os.Stat(ws.RootDir)
	if exists && err != nil {
		t.Fatalf("retained root lost: %v", err)
	}
	if !exists && !os.IsNotExist(err) {
		t.Fatalf("orphan root survives: %v", err)
	}
}
func TestWorktreePruneStartupCrashAndOtherOwner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	orphan := f.acquire(t, executor.LeaseRef{Token: "absent", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
	l := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "other-owner", f.source, []string{"codex", "engine"})
	if err := l.Enqueue(context.Background(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "live", ProjectRoot: f.source, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	live := f.acquire(t, executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}, "allocating", executor.WorktreeRecoveryUnsettled, "live")
	f.start(t)
	requirePruneRoot(t, orphan, false)
	requirePruneRoot(t, live, true)
	data, err := os.ReadFile(f.reportPath())
	if err != nil {
		t.Fatal(err)
	}
	var report worktreePruneReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Retained) != 1 || report.Retained[0].Reason != "live-lease" {
		t.Fatalf("live owner protection report=%+v", report)
	}
}
func TestWorktreePrunePreservationRestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	ws := f.acquire(t, executor.LeaseRef{Token: "inspection", Generation: "1"}, "ready", executor.WorktreeInspectionOnly)
	store, err := daemonesc.NewStore(filepath.Join(f.source, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	esc, err := store.CreateEscalation(context.Background(), &daemonesc.Escalation{TaskID: ws.TaskID, WorktreePath: ws.RootDir, Question: "inspect", Metadata: map[string]string{"worktree_path": ws.RootDir}})
	if err != nil {
		t.Fatal(err)
	}
	f.start(t)
	requirePruneRoot(t, ws, true)
	data, err := os.ReadFile(f.reportPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), ws.RootDir) {
		t.Fatalf("inspection missing report: %s", data)
	}
	if _, err = store.ResolveEscalation(context.Background(), esc.ID, "done", "operator"); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	requirePruneRoot(t, ws, false)
}
func TestWorktreePruneTerminalRetainedReported(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, state := range []string{"ready", "allocating"} {
		t.Run(state, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			l := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "old-owner", f.source, []string{"codex", "engine"})
			if err := l.Enqueue(context.Background(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "terminal", ProjectRoot: f.source, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			ws := f.acquire(t, executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}, state, executor.WorktreeRecoveryUnsettled)
			if _, err := f.store.DB().Exec(`UPDATE task_queue SET task_id=?,status='failed',lease_expires_at=NULL WHERE id=?`, ws.TaskID, grant.RowID); err != nil {
				t.Fatal(err)
			}
			f.start(t)
			requirePruneRoot(t, ws, true)
			data, err := os.ReadFile(f.reportPath())
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"task", "lease_id", "generation", "reason", "root_path", "age_seconds", "manual_command", "why"} {
				if !strings.Contains(string(data), `"`+field+`"`) {
					t.Errorf("missing %s: %s", field, data)
				}
			}
		})
	}
}

func (f *workspacePruneFixture) certificate(t *testing.T, ws *executor.Workspace, value string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	ref, ok := record.LeaseReference()
	if !ok {
		t.Fatal("missing identity")
	}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: record.HeartbeatInterval, ServerTime: record.LastRenewalServerTime}})
	if err != nil {
		t.Fatal(err)
	}
	if value == executor.WorktreeCleanupReady {
		// A non-lost same-root reporter positively completed and cleared recovery.
		// Persist the evidence without deleting; only the authorized prune acts here.
		state := executor.NewWorkspaceRecoveryState(false)
		state.TerminalConfirmed()
		allowed, err := state.PrepareCleanup(context.Background(), p, ws)
		if err != nil || !allowed {
			t.Fatalf("release=%v,%v", allowed, err)
		}
	} else if err := p.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(context.Background(), ws, value); err != nil {
		t.Fatal(err)
	}
}
func (f *workspacePruneFixture) resolveInspection(t *testing.T, ws *executor.Workspace) {
	t.Helper()
	store, err := daemonesc.NewStore(filepath.Join(f.source, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	esc, err := store.CreateEscalation(context.Background(), &daemonesc.Escalation{TaskID: ws.TaskID, WorktreePath: ws.RootDir, Question: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveEscalation(context.Background(), esc.ID, "done", "operator"); err != nil {
		t.Fatal(err)
	}
}

func withPruneFixtureGrant(ctx context.Context, lease executor.TaskLease) context.Context {
	binding := executor.LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.ProvisionOptsFromLease(lease).Lease}
	return executor.WithManagedEntryCheck(executor.WithLeaseBinding(ctx, binding), context.Cause)
}

func TestWorktreePruneLostRootProofArms(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, proof := range []string{"completion", "inspection"} {
		t.Run(proof, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			ws := f.acquire(t, executor.LeaseRef{Token: "lost", Generation: "1"}, "ready", executor.WorktreeRecoveryUnsettled)
			// Exercise the actual runtime's loss exit with preexisting material.
			guard := &pruneLossGuard{}
			provider := &pruneLostProvider{ws: ws}
			lease := executor.TaskLease{TaskID: ws.TaskID, LeaseToken: "lost", LeaseGeneration: "1", Contract: executor.TaskContract{RevisionBudget: 1}}
			runner := executor.NewRunnerRuntime(lease, provider, &pruneLostEngine{guard: guard}, nil, &pruneTaskSource{})
			if err := runner.Run(withPruneFixtureGrant(executor.WithLeaseLossGuard(context.Background(), guard), lease)); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("loser=%v", err)
			}
			if provider.cleaned {
				t.Fatal("loser cleaned its workspace")
			}
			requirePruneRoot(t, ws, true)
			f.start(t)
			requirePruneRoot(t, ws, true)
			data, err := os.ReadFile(f.reportPath())
			if err != nil {
				t.Fatal(err)
			}
			var report worktreePruneReport
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Retained) != 1 {
				t.Fatalf("report=%+v", report)
			}
			entry := report.Retained[0]
			if entry.Task == nil || *entry.Task != ws.TaskID || entry.LeaseID == nil || *entry.LeaseID != coreworker.LeaseID(executor.LeaseRef{Token: "lost", Generation: "1"}) || entry.Generation == nil || *entry.Generation != "1" || entry.Reason == "" || entry.RootPath != ws.RootDir || entry.AgeSeconds == nil || entry.ManualCommand == "" || entry.Why == "" {
				t.Fatalf("incomplete lost report=%+v", entry)
			}
			if proof == "completion" {
				f.certificate(t, ws, executor.WorktreeCleanupReady)
			} else {
				f.certificate(t, ws, executor.WorktreeInspectionOnly)
				f.resolveInspection(t, ws)
			}
			requirePruneRoot(t, ws, true)
			f.start(t)
			// A certificate settles recovery references, not the observation of
			// a turn interrupted by lease loss. Pending evidence still holds.
			requirePruneRoot(t, ws, true)
			data, err = os.ReadFile(f.reportPath())
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Retained) != 1 || report.Retained[0].Reason != "external-effect-hold" {
				t.Fatalf("lost observation hold: %+v", report)
			}
			t.Run("settled_control", func(t *testing.T) {
				control := newWorkspacePruneFixture(t)
				clean := control.acquire(t, executor.LeaseRef{Token: "settled", Generation: "1"}, "ready", executor.WorktreeRecoveryUnsettled)
				if proof == "completion" {
					control.certificate(t, clean, executor.WorktreeCleanupReady)
				} else {
					control.certificate(t, clean, executor.WorktreeInspectionOnly)
					control.resolveInspection(t, clean)
				}
				control.start(t)
				requirePruneRoot(t, clean, false)
			})
		})
	}
}

type pruneLossGuard struct{ lost bool }

func (g *pruneLossGuard) LossError() error {
	if g.lost {
		return &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}}
	}
	return nil
}

type pruneLostProvider struct {
	ws      *executor.Workspace
	cleaned bool
}

func (p *pruneLostProvider) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return p.ws, nil
}
func (p *pruneLostProvider) Cleanup(context.Context, *executor.Workspace) error {
	p.cleaned = true
	return nil
}

type pruneLostEngine struct{ guard *pruneLossGuard }

func (e *pruneLostEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.guard.lost = true
	return gate.StageOutput{}, e.guard.LossError()
}

type pruneTaskSource struct{}

func (*pruneTaskSource) AckTask(context.Context, string) error                            { return nil }
func (*pruneTaskSource) Progress(context.Context, string, int, string) error              { return nil }
func (*pruneTaskSource) Complete(context.Context, string, executor.RunResult) error       { return nil }
func (*pruneTaskSource) Fail(context.Context, string, string) error                       { return nil }
func (*pruneTaskSource) Escalate(context.Context, string, executor.EscalationEvent) error { return nil }

func TestWorktreePruneMissingOrFailedResolve(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, mode := range []string{"missing", "failed"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			ws := f.acquire(t, executor.LeaseRef{Token: "inspection", Generation: "1"}, "ready", executor.WorktreeInspectionOnly)
			if mode == "failed" {
				store, err := daemonesc.NewStore(filepath.Join(f.source, ".weft", "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				if _, err := store.CreateEscalation(context.Background(), &daemonesc.Escalation{TaskID: ws.TaskID, WorktreePath: ws.RootDir, Question: "inspect"}); err != nil {
					t.Fatal(err)
				}
				if _, err := store.ResolveEscalation(context.Background(), "missing-id", "answer", "operator"); err == nil {
					t.Fatal("expected failed resolve")
				}
			}
			f.start(t)
			requirePruneRoot(t, ws, true)
			if _, err := os.Stat(f.reportPath()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestWorktreePruneReportSourceStatusUnchanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	before := pruneGit(t, f.source, "status", "--porcelain")
	check := func() {
		t.Helper()
		if after := pruneGit(t, f.source, "status", "--porcelain"); after != before {
			t.Fatalf("source changed: before=%q after=%q", before, after)
		}
	}
	a := f.acquire(t, executor.LeaseRef{Token: "a", Generation: "1"}, "ready", executor.WorktreeRecoveryUnsettled)
	f.start(t)
	check()
	if _, err := os.Stat(f.reportPath()); err != nil {
		t.Fatal(err)
	}
	b := f.acquire(t, executor.LeaseRef{Token: "b", Generation: "1"}, "ready", executor.WorktreeRecoveryUnsettled)
	f.start(t)
	check()
	data, err := os.ReadFile(f.reportPath())
	if err != nil {
		t.Fatal(err)
	}
	var report worktreePruneReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Retained) != 2 {
		t.Fatalf("update=%+v", report)
	}
	f.certificate(t, a, executor.WorktreeCleanupReady)
	f.certificate(t, b, executor.WorktreeCleanupReady)
	f.start(t)
	check()
	if _, err := os.Stat(f.reportPath()); !os.IsNotExist(err) {
		t.Fatalf("report not deleted: %v", err)
	}
	// Force an actual atomic-rename failure, not an ignored injected error.
	if err := os.Mkdir(f.reportPath(), 0700); err != nil {
		t.Fatal(err)
	}
	report.Retained = append(report.Retained, retainedWorktree{RootPath: "retained"})
	if err := writeWorktreePruneReport(f.reportPath(), report); err == nil {
		t.Fatal("expected report write failure")
	}
	check()
}
func TestWorktreePruneIncompleteReportKeepsEarlierEntries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	ws := f.acquire(t, executor.LeaseRef{Token: "lost", Generation: "1"}, "ready", executor.WorktreeRecoveryUnsettled)
	f.start(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := pruneWorkerWorkspaces(ctx, f.store, f.source, f.runtime, time.Now().UTC()); err == nil {
		t.Fatal("expected interrupted scan")
	}
	data, err := os.ReadFile(f.reportPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), ws.RootDir) {
		t.Fatalf("incomplete scan erased retained entry: %s", data)
	}
}
func TestWorktreePruneReportFieldsAndShellQuoting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	source := "/source's root"
	root := "/tree's space"
	ref := executor.WorktreeRecord{TaskID: "task", LeaseToken: "token", LeaseGeneration: "1", CreatedAt: time.Now().UTC().Add(-time.Minute)}
	entry := retainedEntry(executor.ManagedWorktreeEntry{Record: &ref, RootDir: root}, source, "recovery-unsettled", time.Now().UTC())
	out, err := exec.Command("sh", "-c", "set -- "+entry.ManualCommand+`; printf '%s\000' "$@"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	want := []string{"git", "-C", source, "worktree", "remove", "--force", "--", root}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("quoted argv=%q", got)
	}
	canonical, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(canonical, "reports", "source.json")
	report := worktreePruneReport{Version: worktreePruneReportVersion, Source: source, Complete: true, Retained: []retainedWorktree{entry}}
	if err := writeWorktreePruneReport(path, report); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		path string
		mode os.FileMode
	}{{path, 0600}, {filepath.Dir(path), 0700}} {
		stat, err := os.Stat(check.path)
		if err != nil || stat.Mode().Perm() != check.mode {
			t.Fatalf("permissions=%v,%v", stat, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var round worktreePruneReport
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(round.Retained, report.Retained) {
		t.Fatalf("round trip=%+v", round)
	}
}
func TestWorktreePrunePluginEmptyRootRefused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	if err := pruneWorkerWorkspaces(context.Background(), f.store, "", f.runtime, time.Now().UTC()); err == nil {
		t.Fatal("empty root admitted")
	}
}

// An allocating record alone cannot distinguish a pre-publication crash from
// a partial Provision allocation retained after a refused terminal report.
func TestWorktreePruneAllocatingRecoveryHoldRetained(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	ref := executor.LeaseRef{Token: "held-allocation", Generation: "1"}
	ws := f.acquire(t, ref, "allocating", executor.WorktreeRecoveryUnsettled)
	path := filepath.Join(filepath.Dir(ws.RootDir), "record.json")
	read := func() executor.WorktreeRecord {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var r executor.WorktreeRecord
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	before := read()
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: before.LastRenewalServerTime}})
	if err != nil {
		t.Fatal(err)
	}
	state := executor.NewWorkspaceRecoveryState(false)
	if err := state.Hold(context.Background(), p, ws); err != nil {
		t.Fatal(err)
	}
	after := read()
	if !before.Equal(&after) {
		t.Fatalf("fixture no longer reproduces the indistinguishable hold: before=%+v after=%+v", before, after)
	}
	f.start(t)
	requirePruneRoot(t, ws, true)
}

// Both runners produce the durable evidence that startup prune must respect.
func TestWorktreePruneRunnerPreservationMatrix(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, runner := range []string{"runtime", "workflow"} {
		for _, outcome := range []string{"HUMAN_REVIEW_REQUESTED", "BUDGET_EXHAUSTED", "GATE_UNAVAILABLE", "terminal-refusal", "audit-recovery", "shutdown-checkpoint"} {
			t.Run(runner+"/"+outcome, func(t *testing.T) {
				f := newWorkspacePruneFixture(t)
				ref := executor.LeaseRef{Token: "matrix", Generation: "1"}
				p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, SourceRoot: f.source, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().Add(-time.Hour)}})
				if err != nil {
					t.Fatal(err)
				}
				provider := &pruneMatrixProvider{Provisioner: p}
				store, err := daemonesc.NewStore(filepath.Join(f.source, ".weft", "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				source := &pruneMatrixSource{store: store, outcome: outcome}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				engine := &pruneMatrixEngine{outcome: outcome, cancel: cancel}
				gates := &pruneMatrixGates{outcome: outcome}
				lease := executor.TaskLease{Run: executor.RunBinding{RunID: "fixture-run"}, TaskID: "matrix-task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, TaskSpec: []byte(`{}`), RequiredEngine: "codex", Contract: executor.TaskContract{RevisionBudget: 0, GateNames: []string{"inspect"}, RepoURL: f.source}}
				ctx = withPruneFixtureGrant(ctx, lease)
				cp := sqlite.NewSQLiteCheckpointStore(f.store.DB())
				checkpoints := pruneMatrixCheckpoints{CheckpointStore: cp, fixtureCtx: t.Context()}
				if runner == "runtime" {
					r := executor.NewRunnerRuntime(lease, provider, engine, gates, source)
					r.SetCheckpointStore(checkpoints)
					if outcome == "HUMAN_REVIEW_REQUESTED" {
						r.SetEscalationClassifier(pruneHumanPolicy{coreworker.DefaultRetryPolicyProvider()})
					}
					err = r.Run(ctx)
				} else {
					lease.Workflow = &executor.WorkflowSpec{ProcessYAML: pruneMatrixProcess, StartState: "working", TargetState: "checked"}
					r := coreworker.NewWorkflowRunner(source, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provider, gates)
					r.SetCheckpointStore(checkpoints)
					if outcome == "HUMAN_REVIEW_REQUESTED" {
						r.SetRetryPolicyProvider(pruneHumanPolicy{coreworker.DefaultRetryPolicyProvider()})
					}
					err = r.RunWorkflow(ctx, &lease)
				}
				switch outcome {
				case "terminal-refusal":
					var terminal *executor.TerminalReportError
					if !errors.As(err, &terminal) {
						t.Fatalf("want terminal refusal: %v", err)
					}
				case "audit-recovery":
					var audit *executor.GateEvaluationRecoveryError
					if !errors.As(err, &audit) {
						t.Fatalf("want audit recovery: %v", err)
					}
				case "shutdown-checkpoint":
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("want shutdown: %v", err)
					}
				default:
					var handled *executor.HandledRunError
					if !errors.As(err, &handled) || source.event == nil || source.event.Reason != outcome {
						t.Fatalf("want %s: %v", outcome, err)
					}
				}
				ws := provider.ws
				if ws == nil {
					t.Fatal("runner did not acquire workspace")
				}
				requirePruneRoot(t, ws, true)
				if source.event != nil && source.event.Metadata["worktree_path"] != ws.RootDir {
					t.Fatalf("escalation path=%+v", source.event)
				}
				if outcome == "shutdown-checkpoint" {
					checkpoint := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: ws.TaskID, LeaseToken: ref.Token, WorkspacePath: ws.RootDir})
					if err := cp.SaveCheckpoint(context.Background(), checkpoint); err != nil {
						t.Fatal(err)
					}
				}
				var logs bytes.Buffer
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })
				f.start(t)
				requirePruneRoot(t, ws, true)
				data, err := os.ReadFile(f.reportPath())
				if err != nil {
					t.Fatal(err)
				}
				var report worktreePruneReport
				if err := json.Unmarshal(data, &report); err != nil {
					t.Fatal(err)
				}
				if len(report.Retained) != 1 {
					t.Fatalf("retention=%+v", report)
				}
				entry := report.Retained[0]
				found := false
				for _, line := range strings.Split(logs.String(), "\n") {
					var warning map[string]any
					if json.Unmarshal([]byte(line), &warning) == nil && warning["msg"] == "managed worktree retained" && warning["task"] == ws.TaskID && warning["lease_id"] == coreworker.LeaseID(ref) && warning["token"] == nil && warning["generation"] == ref.Generation && warning["reason"] == entry.Reason && warning["level"] == "WARN" {
						found = true
					}
				}
				if !found {
					t.Fatalf("missing structured warning: %s", logs.String())
				}
				if source.escalationID != "" {
					if _, err := store.ResolveEscalation(context.Background(), source.escalationID, "reviewed", "operator"); err != nil {
						t.Fatal(err)
					}
					f.start(t)
					requirePruneRoot(t, ws, false)
				} else {
					// Missing checkpoint alone never releases a report/audit/shutdown hold.
					if err := cp.DeleteCheckpoint(context.Background(), ws.TaskID); err != nil {
						t.Fatal(err)
					}
					f.start(t)
					requirePruneRoot(t, ws, true)
				}
			})
		}
	}
}

const pruneMatrixProcess = `
process: {name: prune-matrix}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: inspect
`

type pruneMatrixProvider struct {
	executor.Provisioner
	ws *executor.Workspace
}

// The prune fixture supplies entry confirmation without a live queue row.
// This restores the fixture's pre-C.2 unscoped checkpoint path.
type pruneMatrixCheckpoints struct {
	executor.CheckpointStore
	fixtureCtx context.Context
}

func (p pruneMatrixCheckpoints) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.CheckpointStore.SaveCheckpoint(p.fixtureCtx, cp)
}

func (p pruneMatrixCheckpoints) DeleteCheckpoint(ctx context.Context, taskID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.CheckpointStore.DeleteCheckpoint(p.fixtureCtx, taskID)
}

func (p *pruneMatrixProvider) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.Provisioner.Provision(ctx, opts)
	p.ws = ws
	return ws, err
}
func (p *pruneMatrixProvider) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	return p.Provisioner.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(ctx, ws, value)
}
func (*pruneMatrixProvider) VerifiesTeardown() {}

type pruneMatrixSource struct {
	pruneTaskSource
	store        *daemonesc.Store
	outcome      string
	event        *executor.EscalationEvent
	escalationID string
}

func (*pruneMatrixSource) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
func (s *pruneMatrixSource) Complete(context.Context, string, executor.RunResult) error {
	if s.outcome == "terminal-refusal" {
		return errors.New("report unavailable")
	}
	return nil
}
func (s *pruneMatrixSource) RecordGateEvaluation(context.Context, executor.GateEvaluationRecord) error {
	if s.outcome == "audit-recovery" {
		return errors.New("audit unavailable")
	}
	return nil
}
func (s *pruneMatrixSource) Escalate(ctx context.Context, _ string, event executor.EscalationEvent) error {
	s.event = &event
	r, err := s.store.CreateEscalation(ctx, &daemonesc.Escalation{TaskID: "matrix-task", WorktreePath: event.Metadata["worktree_path"], Question: "inspect", Metadata: event.Metadata})
	if err == nil {
		s.escalationID = r.ID
	}
	return err
}

type pruneMatrixEngine struct {
	outcome string
	cancel  context.CancelFunc
}

func (e *pruneMatrixEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	if e.outcome == "shutdown-checkpoint" {
		e.cancel()
		return gate.StageOutput{}, context.Canceled
	}
	return gate.StageOutput{}, nil
}

type pruneMatrixGates struct{ outcome string }

func (g *pruneMatrixGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	if g.outcome == "GATE_UNAVAILABLE" || g.outcome == "audit-recovery" {
		return nil, &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("gate unavailable")}
	}
	return &gate.RunResult{Accepted: g.outcome == "terminal-refusal", GateFamilyName: "inspect", Violations: []gate.Violation{{Description: "review"}}, Results: []gate.GateResult{{GateName: "inspect", Passed: g.outcome == "terminal-refusal"}}}, nil
}

type pruneHumanPolicy struct{ coreworker.RetryPolicyProvider }

func (pruneHumanPolicy) ShouldEscalate([]gate.Violation, []any) bool { return true }
func (pruneHumanPolicy) EscalationPrompt(string, []gate.Violation, []any, string) (string, []string) {
	return "review?", nil
}
func (pruneHumanPolicy) Partition(_ string, v []gate.Violation, a []any) ([]gate.Violation, []any, []gate.Violation, []any) {
	return nil, nil, v, a
}

func TestWorktreePrunePublishedHoldRetained(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	ref := executor.LeaseRef{Token: "published-hold", Generation: "1"}
	ws := f.acquire(t, ref, "ready", executor.WorktreeRecoveryUnsettled)
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: f.base, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.NewWorkspaceRecoveryState(false).Hold(context.Background(), p, ws); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	requirePruneRoot(t, ws, true)
	data, err := os.ReadFile(f.reportPath())
	if err != nil || !strings.Contains(string(data), "recovery-unsettled") {
		t.Fatalf("held report=%s,%v", data, err)
	}
}

func TestWorktreePruneUnpublishedTerminalDeleted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	l := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "owner", f.source, []string{"codex", "engine"})
	if err := l.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "terminal", ProjectRoot: f.source, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ws := f.acquire(t, executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}, "allocating", executor.WorktreeUnpublished)
	if _, err := f.store.DB().Exec(`UPDATE task_queue SET status='failed',lease_expires_at=NULL,task_id=? WHERE id=?`, ws.TaskID, grant.RowID); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	requirePruneRoot(t, ws, false)
	if _, err := os.Stat(f.reportPath()); !os.IsNotExist(err) {
		t.Fatalf("empty report remains: %v", err)
	}
}
