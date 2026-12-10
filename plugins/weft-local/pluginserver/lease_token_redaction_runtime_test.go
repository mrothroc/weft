package pluginserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

// captureLeaseTokenLogs routes the default slog logger to a buffer for the
// duration of the test. Leasers capture slog.Default() at construction, so
// this must run before any backend or leaser is built.
func captureLeaseTokenLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

// requireNoLeaseToken fails when an outward surface carries the lease token
// bytes. The token is a fresh queue row id, so a match cannot be accidental.
func requireNoLeaseToken(t *testing.T, surface, token string, data []byte) {
	t.Helper()
	if token == "" {
		t.Fatalf("%s: empty lease token; the check would prove nothing", surface)
	}
	if bytes.Contains(data, []byte(token)) {
		t.Errorf("%s carries the lease token %q:\n%s", surface, token, data)
	}
}

func requireLeaseFingerprint(t *testing.T, surface string, ref executor.LeaseRef, data []byte) {
	t.Helper()
	if !bytes.Contains(data, []byte(coreworker.LeaseID(ref))) {
		t.Errorf("%s lacks the public lease fingerprint for operator correlation:\n%s", surface, data)
	}
}

func queueRowToken(t *testing.T, store *sqlite.SQLiteStore, taskID string) executor.LeaseRef {
	t.Helper()
	var ref executor.LeaseRef
	if err := store.DB().QueryRow(`SELECT id, CAST(lease_generation AS TEXT) FROM task_queue WHERE task_id=?`, taskID).Scan(&ref.Token, &ref.Generation); err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestLeaseTokenAbsentFromOutwardSurfaces drives the real reap,
// retained-worktree, preparation-refusal and renewal-refusal paths and checks
// that the captured logs, refusal messages and details, and the prune report
// carry the public lease fingerprint and task id, never the token bytes.
// Session metadata keeps the token as private persisted state that authority
// and adoption read; no handler serializes it outward.
func TestLeaseTokenAbsentFromOutwardSurfaces(t *testing.T) {
	t.Run("reap", func(t *testing.T) {
		logs := captureLeaseTokenLogs(t)
		backend, store, root, task := leaseTokenBackend(t)
		enqueueLeaseTokenRow(t, backend, root, task.ID)
		ref := queueRowToken(t, store, task.ID)
		if _, err := store.DB().Exec(`UPDATE tasks SET status='cancelled' WHERE id=?`, task.ID); err != nil {
			t.Fatal(err)
		}
		_, _ = backend.handleLease(t.Context(), leaseTokenLeaseParams(t))
		if !strings.Contains(logs.String(), "no longer in a work state") {
			t.Fatalf("reap path not reached: %s", logs.String())
		}
		requireNoLeaseToken(t, "reap log", ref.Token, logs.Bytes())
		requireLeaseFingerprint(t, "reap log", ref, logs.Bytes())
	})

	t.Run("preparation_refusal", func(t *testing.T) {
		logs := captureLeaseTokenLogs(t)
		backend, store, root, task := leaseTokenBackend(t)
		enqueueLeaseTokenRow(t, backend, root, task.ID)
		ref := queueRowToken(t, store, task.ID)
		if _, err := store.DB().Exec(`UPDATE task_queue SET admission_key=NULL WHERE task_id=?`, task.ID); err != nil {
			t.Fatal(err)
		}
		_, err := backend.handleLease(t.Context(), leaseTokenLeaseParams(t))
		requireRunIdentityRefusal(t, "preparation refusal", err, ref, task.ID)
		requireNoLeaseToken(t, "preparation log", ref.Token, logs.Bytes())
	})

	t.Run("renewal_refusal", func(t *testing.T) {
		logs := captureLeaseTokenLogs(t)
		backend, store, root, task := leaseTokenBackend(t)
		enqueueLeaseTokenRow(t, backend, root, task.ID)
		raw, err := backend.handleLease(t.Context(), leaseTokenLeaseParams(t))
		if err != nil {
			t.Fatal(err)
		}
		var lease daemonproto.WorkerLeaseResult
		if err := json.Unmarshal(raw, &lease); err != nil {
			t.Fatal(err)
		}
		ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
		if _, err := store.DB().Exec(`UPDATE task_queue SET admission_key=NULL WHERE id=?`, lease.LeaseToken); err != nil {
			t.Fatal(err)
		}
		_, err = backend.handleRenew(t.Context(), redispatchRaceJSON(t, redispatchRaceBinding(lease)))
		requireRunIdentityRefusal(t, "renewal refusal", err, ref, task.ID)
		requireNoLeaseToken(t, "renewal log", ref.Token, logs.Bytes())
	})

	t.Run("retained_worktree", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		logs := captureLeaseTokenLogs(t)
		f := newWorkspacePruneFixture(t)
		l := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "old-owner", f.source, []string{"codex", "engine"})
		if err := l.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "retained-task", ProjectRoot: f.source, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
			t.Fatal(err)
		}
		grant, err := l.LeaseTask(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
		ws := f.acquire(t, ref, "ready", executor.WorktreeRecoveryUnsettled, "retained-task")
		if _, err := f.store.DB().Exec(`UPDATE task_queue SET status='failed',lease_expires_at=NULL WHERE id=?`, grant.RowID); err != nil {
			t.Fatal(err)
		}
		f.start(t)
		requirePruneRoot(t, ws, true)
		report, err := os.ReadFile(f.reportPath())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs.String(), "managed worktree retained") {
			t.Fatalf("retained-worktree path not reached: %s", logs.String())
		}
		requireNoLeaseToken(t, "retained worktree log", ref.Token, logs.Bytes())
		requireNoLeaseToken(t, "prune report", ref.Token, report)
		requireLeaseFingerprint(t, "retained worktree log", ref, logs.Bytes())
		requireLeaseFingerprint(t, "prune report", ref, report)
	})
}

func leaseTokenBackend(t *testing.T) (*daemonWorkerBackend, *sqlite.SQLiteStore, string, *model.Task) {
	t.Helper()
	store, root := newEscalateCrashStore(t)
	backend := newEscalateCrashBackend(t, store, root)
	redispatchRaceMustCall(t, backend.handleRegister, hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "redaction-holder", Labels: map[string]string{coreworker.ProjectRootLabel: root}}})
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "lease token redaction"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := backend.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "redaction", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	return backend, store, root, task
}

func enqueueLeaseTokenRow(t *testing.T, backend *daemonWorkerBackend, root, taskID string) {
	t.Helper()
	if err := backend.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: taskID, ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
}

func leaseTokenLeaseParams(t *testing.T) json.RawMessage {
	t.Helper()
	return redispatchRaceJSON(t, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1})
}

func requireRunIdentityRefusal(t *testing.T, surface string, err error, ref executor.LeaseRef, taskID string) {
	t.Helper()
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Details[daemonproto.ErrorKindDetailKey] != "run_identity_required" {
		t.Fatalf("%s: want a run_identity_required refusal, got %v", surface, err)
	}
	details, marshalErr := json.Marshal(protocol.Details)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	requireNoLeaseToken(t, surface+" message", ref.Token, []byte(err.Error()))
	requireNoLeaseToken(t, surface+" details", ref.Token, details)
	if protocol.Details["task_id"] != taskID {
		t.Errorf("%s details lack the task id: %s", surface, details)
	}
	if lease, _ := protocol.Details["lease_id"].(string); lease == "" {
		t.Errorf("%s details lack the public lease fingerprint: %s", surface, details)
	}
}
