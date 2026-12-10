package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

const (
	startupPruneLog  = "worker startup worktree prune complete"
	periodicPruneLog = "worker periodic worktree prune complete"
	skippedPruneLog  = "worker worktree prune skipped"
)

type pruneLogStream chan map[string]any

func (logs pruneLogStream) Write(data []byte) (int, error) {
	var row map[string]any
	if err := json.Unmarshal(data, &row); err != nil {
		return 0, err
	}
	switch row["msg"] {
	case startupPruneLog, periodicPruneLog, skippedPruneLog:
		logs <- row
	}
	return len(data), nil
}

func watchPruneLogs(t *testing.T) pruneLogStream {
	t.Helper()
	logs := make(pruneLogStream, 16)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

func (logs pruneLogStream) next(t *testing.T, message string) map[string]any {
	t.Helper()
	row := requireFramedEvent(t, logs, message)
	if row["msg"] != message || row["level"] != "INFO" {
		t.Fatalf("want INFO %q, got %v", message, row)
	}
	return row
}

func (logs pruneLogStream) requireEmpty(t *testing.T) {
	t.Helper()
	select {
	case row := <-logs:
		t.Fatalf("unexpected prune log: %v", row)
	default:
	}
}

type manualPruneTicker struct {
	ticks   chan time.Time
	stopped chan struct{}
}

func injectPruneTicks(t *testing.T, b *daemonWorkerBackend) <-chan manualPruneTicker {
	t.Helper()
	started := make(chan manualPruneTicker, 4)
	b.pruneTicks = func(interval time.Duration) (<-chan time.Time, func()) {
		if interval != 5*time.Minute {
			t.Errorf("prune tick interval = %s", interval)
		}
		ticker := manualPruneTicker{make(chan time.Time, 1), make(chan struct{})}
		started <- ticker
		return ticker.ticks, func() { close(ticker.stopped) }
	}
	return started
}

func startPeriodicPruneSession(t *testing.T, b *daemonWorkerBackend) *framedTestSession {
	t.Helper()
	r := NewRegistry()
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodWorkerRegister, b.handleRegister)
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodWorkerDeregister, b.handleDeregister)
	return startFramedTestSession(t, r, nil)
}

func sendPruneRegister(s *framedTestSession, root string) {
	s.send(framedRequest(daemonproto.ComponentDaemon, daemonproto.MethodWorkerRegister, "register", daemonproto.WorkerRegisterParams{
		Identity: coreworker.WorkerIdentity{WorkerID: "pruner", Engines: []string{"codex", "engine"}, Labels: map[string]string{coreworker.ProjectRootLabel: root}},
	}))
}

func requirePruneRegister(s *framedTestSession) {
	s.t.Helper()
	resp := s.response()
	var result coreworker.RegisterResponse
	if err := json.Unmarshal(resp.Result, &result); resp.Error != nil || err != nil || !result.Accepted {
		s.t.Fatalf("registration failed: %+v, %v", resp, err)
	}
}

func TestWorktreePrunePeriodicReclaimsReleasedAndRetainsLive(t *testing.T) {
	f := newWorkspacePruneFixture(t)
	b := newPruneFixtureBackend(t, f)
	started, logs := injectPruneTicks(t, b), watchPruneLogs(t)
	released := f.acquire(t, executor.LeaseRef{Token: "released", Generation: "1"}, "ready", executor.WorktreeRecoveryUnsettled)
	other := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "other-owner", f.source, []string{"codex"})
	if err := other.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "live", ProjectRoot: f.source, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := other.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	live := f.acquire(t, executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}, "allocating", executor.WorktreeRecoveryUnsettled, "live")
	path := filepath.Join(filepath.Dir(live.RootDir), "record.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := startPeriodicPruneSession(t, b)
	sendPruneRegister(s, f.source)
	requirePruneRegister(s)
	logs.next(t, startupPruneLog)
	ticker := requireFramedEvent(t, started, "registration to arm its periodic ticker")
	requirePruneRoot(t, released, true)
	f.certificate(t, released, executor.WorktreeCleanupReady)
	for _, deletions := range []float64{1, 0} {
		ticker.ticks <- time.Now()
		row := logs.next(t, periodicPruneLog)
		if row["deleted"] != deletions || row["retained"] != float64(1) || row["incomplete"] != false {
			t.Fatalf("unexpected periodic summary: %v", row)
		}
	}
	requirePruneRoot(t, released, false)
	requirePruneRoot(t, live, true)
	if entries := pruneGit(t, f.source, "worktree", "list", "--porcelain"); strings.Contains(entries, released.RootDir) || !strings.Contains(entries, live.RootDir) {
		t.Fatalf("unexpected Git worktree registrations: %s", entries)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatalf("live worktree record changed: %v", err)
	}
	data, err := os.ReadFile(f.reportPath())
	var report worktreePruneReport
	if err != nil || json.Unmarshal(data, &report) != nil || len(report.Retained) != 1 || report.Retained[0].Reason != "live-lease" || report.Retained[0].RootPath != live.RootDir {
		t.Fatalf("live worktree protection: report=%s err=%v", data, err)
	}
	logs.requireEmpty(t)
}

func TestWorktreePrunePeriodicTickerRetired(t *testing.T) {
	for _, action := range []string{"replace", "deregister"} {
		t.Run(action, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			b := newPruneFixtureBackend(t, f)
			started, logs := injectPruneTicks(t, b), watchPruneLogs(t)
			s := startPeriodicPruneSession(t, b)
			sendPruneRegister(s, f.source)
			requirePruneRegister(s)
			logs.next(t, startupPruneLog)
			old := requireFramedEvent(t, started, "initial ticker")
			disposable := f.acquire(t, executor.LeaseRef{Token: "after-startup", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
			if action == "replace" {
				replacement := newWorkspacePruneFixture(t)
				sendPruneRegister(s, replacement.source)
				requirePruneRegister(s)
				logs.next(t, startupPruneLog)
				requireFramedEvent(t, started, "replacement ticker")
			} else {
				s.send(framedRequest(daemonproto.ComponentDaemon, daemonproto.MethodWorkerDeregister, "deregister", nil))
				if resp := s.response(); resp.Error != nil {
					t.Fatalf("deregister: %v", resp.Error)
				}
			}
			awaitFramedSignal(t, old.stopped, "retired ticker to stop")
			old.ticks <- time.Now()
			_ = s.input.Close()
			if err := requireFramedEvent(t, s.done, "session EOF"); err != nil {
				t.Fatal(err)
			}
			requirePruneRoot(t, disposable, true)
			logs.requireEmpty(t)
		})
	}
}

func holdPeriodicPruneRemoval(t *testing.T, b *daemonWorkerBackend) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	proceed, release := framedBarrier(t)
	b.pruneRemove = func(ctx context.Context, base string, record executor.WorktreeRecord, result ...*executor.WorkspaceResultRef) error {
		close(entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-proceed:
			return executor.RemoveManagedWorktreeTree(ctx, base, record, result...)
		}
	}
	return entered, release
}

func TestWorktreePrunePeriodicOverlapSkipsStartup(t *testing.T) {
	f := newWorkspacePruneFixture(t)
	b := newPruneFixtureBackend(t, f)
	started, logs := injectPruneTicks(t, b), watchPruneLogs(t)
	s := startPeriodicPruneSession(t, b)
	entered, release := holdPeriodicPruneRemoval(t, b)
	sendPruneRegister(s, f.source)
	requirePruneRegister(s)
	logs.next(t, startupPruneLog)
	ticker := requireFramedEvent(t, started, "initial ticker")
	f.acquire(t, executor.LeaseRef{Token: "held", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
	ticker.ticks <- time.Now()
	awaitFramedSignal(t, entered, "periodic removal inside transaction")
	sendPruneRegister(s, f.source)
	if row := logs.next(t, skippedPruneLog); row["trigger"] != "startup" || row["reason"] != "pass_in_progress" {
		t.Fatalf("unexpected skip: %v", row)
	}
	release()
	logs.next(t, periodicPruneLog)
	requirePruneRegister(s)
	select {
	case <-started:
		t.Fatal("same-binding registration started another ticker")
	default:
	}
	logs.requireEmpty(t)
}

func TestWorktreePrunePeriodicSessionDrain(t *testing.T) {
	for _, end := range []string{"EOF", "shutdown", "parent cancellation"} {
		t.Run(end, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			b := newPruneFixtureBackend(t, f)
			started, logs := injectPruneTicks(t, b), watchPruneLogs(t)
			s := startPeriodicPruneSession(t, b)
			entered, canceled := make(chan struct{}), make(chan struct{})
			joined, allowJoin := framedBarrier(t)
			b.pruneRemove = func(ctx context.Context, _ string, _ executor.WorktreeRecord, _ ...*executor.WorkspaceResultRef) error {
				close(entered)
				<-ctx.Done()
				close(canceled)
				<-joined
				return ctx.Err()
			}
			sendPruneRegister(s, f.source)
			requirePruneRegister(s)
			logs.next(t, startupPruneLog)
			ticker := requireFramedEvent(t, started, "initial ticker")
			retained := f.acquire(t, executor.LeaseRef{Token: "shutdown", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
			ticker.ticks <- time.Now()
			awaitFramedSignal(t, entered, "periodic removal inside transaction")
			switch end {
			case "EOF":
				_ = s.input.Close()
			case "shutdown":
				s.send(transport.ShutdownMessage{Type: transport.TypeShutdown})
			case "parent cancellation":
				s.cancel()
			}
			awaitFramedSignal(t, canceled, "session to cancel periodic removal")
			select {
			case err := <-s.done:
				t.Fatalf("session returned before removal joined: %v", err)
			default:
			}
			allowJoin()
			err := requireFramedEvent(t, s.done, "session after joining sweep")
			if (end == "parent cancellation" && !errors.Is(err, context.Canceled)) || (end != "parent cancellation" && err != nil) {
				t.Fatalf("session drain: %v", err)
			}
			awaitFramedSignal(t, ticker.stopped, "ticker stop before session return")
			if row := logs.next(t, periodicPruneLog); row["incomplete"] != true {
				t.Fatalf("cancelled pass summary: %v", row)
			}
			requirePruneRoot(t, retained, true)
			logs.requireEmpty(t)
		})
	}
}

func TestWorktreePrunePeriodicRenewalContention(t *testing.T) {
	for _, mode := range []string{"release", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			b := newPruneFixtureBackend(t, f)
			started, logs := injectPruneTicks(t, b), watchPruneLogs(t)
			s := startPeriodicPruneSession(t, b)
			entered, release := holdPeriodicPruneRemoval(t, b)
			sendPruneRegister(s, f.source)
			requirePruneRegister(s)
			logs.next(t, startupPruneLog)
			ticker := requireFramedEvent(t, started, "initial ticker")
			binding := issuePruneRenewalLease(t, f, b)
			disposable := f.acquire(t, executor.LeaseRef{Token: "disposable", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
			ticker.ticks <- time.Now()
			awaitFramedSignal(t, entered, "periodic removal inside transaction")
			request := redispatchRaceJSON(t, coreproto.WorkerExecutionBinding{ExecutionID: binding.ExecutionID, Lease: &binding.Lease})
			if mode == "deadline" {
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				_, err := b.handleRenew(ctx, request)
				var wire *transport.ProtocolError
				decoded := coreproto.DecodeRenewalError(executor.WithLeaseBinding(ctx, binding), err)
				var transient *executor.RenewalTransientError
				// The handler retains private causes. Assert the outer protocol
				// encoding and the authority verdict received by the worker.
				if !errors.As(err, &wire) || wire.Code != coreproto.CodeRenewalTransient || wire.Details["category"] != "deadline_exceeded" ||
					errors.Is(decoded, executor.ErrLeaseLost) || !errors.As(decoded, &transient) || transient.Category != "deadline_exceeded" {
					t.Fatalf("blocked renewal = %v (decoded %v), want RENEWAL_TRANSIENT/deadline_exceeded", err, decoded)
				}
				t.Logf("blocked renewal = %s/%s", wire.Code, wire.Details["category"])
				release()
			} else {
				waits := f.store.DB().Stats().WaitCount
				result := make(chan error, 1)
				ctx, cancel := context.WithTimeout(t.Context(), framedTestLimit)
				defer cancel()
				go func() {
					raw, err := b.handleRenew(ctx, request)
					if err == nil {
						var ack coreworker.LeaseRenewal
						if json.Unmarshal(raw, &ack) != nil || ack.Lease != binding.Lease || !ack.ExpiresAt.After(ack.ServerTime) {
							err = errors.New("renewal acknowledgment did not match the live lease")
						}
					}
					result <- err
				}()
				probe := time.NewTicker(time.Millisecond)
				defer probe.Stop()
				for f.store.DB().Stats().WaitCount == waits {
					select {
					case err := <-result:
						t.Fatalf("renewal finished before the writer released: %v", err)
					case <-ctx.Done():
						t.Fatal("renewal did not wait for the prune writer")
					case <-probe.C:
					}
				}
				release()
				if err := requireFramedEvent(t, result, "renewal acknowledgment after writer release"); err != nil {
					t.Fatalf("renewal racing prune: %v", err)
				}
				t.Log("renewal acknowledged after writer release")
			}
			if row := logs.next(t, periodicPruneLog); row["deleted"] != float64(1) || row["incomplete"] != false {
				t.Fatalf("periodic prune after renewal: %v", row)
			}
			requirePruneRoot(t, disposable, false)
		})
	}
}

func issuePruneRenewalLease(t *testing.T, f *workspacePruneFixture, b *daemonWorkerBackend) executor.LeaseBinding {
	t.Helper()
	project, err := service.NewProjectService(f.store).Create(t.Context(), model.CreateProject{Name: "prune renewal"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := b.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "live lease", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: f.source, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var lease coreproto.WorkerLeaseResult
	if err := json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	capture, ok := b.executions[lease.ExecutionID]
	b.mu.Unlock()
	if !ok {
		t.Fatal("live execution was not captured")
	}
	return capture.binding
}
