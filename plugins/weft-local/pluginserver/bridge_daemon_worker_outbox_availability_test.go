package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func captureRecoveryLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func assertRecoveryLog(t *testing.T, buf *bytes.Buffer, pause, task, root, message string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["pause_id"] != pause {
			continue
		}
		if entry["level"] != "ERROR" || entry["reason"] != "escalation_recovery_failed" || entry["task_id"] != task || entry["project_root"] != root || !strings.Contains(fmt.Sprint(entry["error"]), message) {
			t.Fatalf("incomplete recovery diagnostic: %s", line)
		}
		return
	}
	t.Fatalf("no recovery diagnostic for %s: %s", pause, buf.String())
}

func seedRecoveryIntent(t *testing.T, s *sqlite.SQLiteStore, root, pause string, version int) {
	t.Helper()
	evt := outboxEvent()
	evt.TaskID = "task-" + pause
	evt.Metadata[workerPauseIDKey] = pause
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`INSERT INTO pending_escalations VALUES(?,?,?,?,?,'2026-10-01T00:00:00.000000000Z',NULL)`, pause, evt.TaskID, root, version, string(raw)); err != nil {
		t.Fatal(err)
	}
}

func constructRecoveryBackend(t *testing.T, s storage.Store, root string) *daemonWorkerBackend {
	t.Helper()
	p, err := weftlocal.New("", weftlocal.WithStore(s), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	b, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatalf("recovery blocked backend construction: %v", err)
	}
	return b
}

func TestWorkerOutboxRecoveryPoisonDoesNotStarve(t *testing.T) {
	s, root := newEscalateCrashStore(t)
	// A whole failed page before the good record proves the failed cursor advances.
	for i := 0; i < 100; i++ {
		seedRecoveryIntent(t, s, root, fmt.Sprintf("bad-%03d", i), 2)
	}
	seedRecoveryIntent(t, s, root, "good", 1)
	logs := captureRecoveryLogs(t)
	constructRecoveryBackend(t, s, root)
	if outboxCount(t, s, false) != 100 || outboxCount(t, s, true) != 1 {
		t.Fatal("poison consumed or good record starved")
	}
	rows := readOutboxEscalations(t, root)
	if len(rows) != 1 || rows[0].Metadata[workerPauseIDKey] != "good" {
		t.Fatalf("good escalation not recreated: %+v", rows)
	}
	for i := 0; i < 100; i++ {
		pause := fmt.Sprintf("bad-%03d", i)
		assertRecoveryLog(t, logs, pause, "task-"+pause, root, "invalid pending escalation identity/version")
	}
	// Another backend start retries the same pending records, without duplicating delivery.
	logs.Reset()
	constructRecoveryBackend(t, s, root)
	assertRecoveryLog(t, logs, "bad-000", "task-bad-000", root, "identity/version")
	if len(readOutboxEscalations(t, root)) != 1 {
		t.Fatal("restart duplicated good escalation")
	}
}

func TestWorkerOutboxRecoveryMissingRoot(t *testing.T) {
	s, root := newEscalateCrashStore(t)
	missing := filepath.Join(t.TempDir(), "removed-project")
	if err := os.Mkdir(missing, 0755); err != nil {
		t.Fatal(err)
	}
	seedRecoveryIntent(t, s, missing, "missing-root", 1)
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	logs := captureRecoveryLogs(t)
	constructRecoveryBackend(t, s, root)
	if outboxCount(t, s, false) != 1 || outboxCount(t, s, true) != 0 {
		t.Fatal("missing-root intent was consumed")
	}
	assertRecoveryLog(t, logs, "missing-root", "task-missing-root", missing, "no such file or directory")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("recovery recreated missing root: %v", err)
	}
}

type recoveryListFailure struct {
	storage.Store
	storage.EscalationOutboxStore
	err   error
	calls int
}

func (s *recoveryListFailure) ListPendingEscalations(context.Context, string, int) ([]storage.PendingEscalation, error) {
	s.calls++
	return nil, s.err
}

func TestWorkerOutboxRecoveryDeadlineAndListFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		allow bool
	}{
		{"deadline", context.DeadlineExceeded, true},
		{"unavailable", errors.New("outbox unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newEscalateCrashStore(t)
			failing := &recoveryListFailure{Store: s, EscalationOutboxStore: s, err: tc.err}
			logs := captureRecoveryLogs(t)
			b := &daemonWorkerBackend{store: failing}
			err := b.reconcileWorkerEscalations()
			if tc.allow {
				if err != nil {
					t.Fatalf("deadline blocked startup: %v", err)
				}
				assertRecoveryLog(t, logs, "", "", "", "context deadline exceeded")
			} else if !errors.Is(err, tc.err) {
				t.Fatalf("list failure lost: %v", err)
			}
			if failing.calls != 1 {
				t.Fatalf("list calls=%d", failing.calls)
			}
		})
	}
}

type recoveryDeliveryDeadline struct {
	*sqlite.SQLiteStore
	calls int
}

func (s *recoveryDeliveryDeadline) DeliverPendingEscalation(context.Context, string, func(storage.PendingEscalation) error) error {
	s.calls++
	return context.DeadlineExceeded
}

func TestWorkerOutboxRecoveryDeliveryDeadline(t *testing.T) {
	s, root := newEscalateCrashStore(t)
	seedRecoveryIntent(t, s, root, "first", 1)
	seedRecoveryIntent(t, s, root, "second", 1)
	failing := &recoveryDeliveryDeadline{SQLiteStore: s}
	logs := captureRecoveryLogs(t)
	constructRecoveryBackend(t, failing, root)
	if failing.calls != 1 {
		t.Fatalf("delivery continued past deadline: calls=%d", failing.calls)
	}
	assertRecoveryLog(t, logs, "first", "task-first", root, "context deadline exceeded")
	if outboxCount(t, s, false) != 2 {
		t.Fatal("deadline consumed pending intents")
	}
}
