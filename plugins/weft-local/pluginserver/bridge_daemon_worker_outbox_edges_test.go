package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestEscalationQuestionOptionsPreservesBehavior(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		event    executor.EscalationEvent
		question string
		options  []string
	}{
		{name: "fallback", event: executor.EscalationEvent{Reason: executor.EscalationReasonHumanReviewRequest, RevisionCount: 2, RevisionBudget: 3, TargetEngine: "codex"}, question: "Escalation: HUMAN_REVIEW_REQUESTED (revisions 2/3)", options: []string{"reassign to codex", "investigate manually"}},
		{name: "explicit", event: executor.EscalationEvent{Question: "choose", Options: []string{"a", "investigate manually"}, TargetEngine: "ignored"}, question: "choose", options: []string{"a", "investigate manually"}},
		{name: "case sensitive", event: executor.EscalationEvent{Question: "choose", Options: []string{"Investigate manually"}}, question: "choose", options: []string{"Investigate manually", "investigate manually"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := json.Marshal(tc.event)
			if err != nil {
				t.Fatal(err)
			}
			q, opts := scheduler.EscalationQuestionOptions(tc.event)
			if q != tc.question || !reflect.DeepEqual(opts, tc.options) {
				t.Fatalf("got %q %v, want %q %v", q, opts, tc.question, tc.options)
			}
			opts[0] = "mutated output"
			after, err := json.Marshal(tc.event)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("helper changed input")
			}
		})
	}
}

// openCheckOutbox observes the seam BEFORE acquiring the real SDLC lock. A
// migrated daemon store must already exist at this point (R1).
type openCheckOutbox struct {
	storage.EscalationOutboxStore
	t     *testing.T
	path  string
	calls int
}

func (o *openCheckOutbox) DeliverPendingEscalation(ctx context.Context, id string, fn func(storage.PendingEscalation) error) error {
	o.calls++
	if info, err := os.Stat(o.path); err != nil || info.IsDir() {
		o.t.Fatalf("daemon store not opened before SDLC delivery: %v", err)
	}
	return o.EscalationOutboxStore.DeliverPendingEscalation(ctx, id, fn)
}

func seedUndeliveredOutbox(t *testing.T) (*sqlite.SQLiteStore, string, storage.PendingEscalation) {
	t.Helper()
	s, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, s, root)
	task := seedEscalateCrashTask(t, b, s, context.Background())
	path := filepath.Join(root, ".weft", "daemon.db")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := sendOutboxEvent(b, task.ID, outboxEvent()); err == nil {
		t.Fatal("expected daemon open failure")
	}
	rows, err := s.ListPendingEscalations(context.Background(), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("pending rows = %d", len(rows))
	}
	return s, root, rows[0]
}

func TestWorkerOutboxOpensBeforeDelivery(t *testing.T) {
	t.Parallel()
	s, root, p := seedUndeliveredOutbox(t)
	path := filepath.Join(root, ".weft", "daemon.db")
	probe := &openCheckOutbox{EscalationOutboxStore: s, t: t, path: path}
	if err := deliverWorkerEscalation(context.Background(), probe, p); err == nil {
		t.Fatal("expected open failure")
	}
	if probe.calls != 0 {
		t.Fatal("SDLC delivery entered despite daemon open failure")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := deliverWorkerEscalation(context.Background(), probe, p); err != nil {
		t.Fatal(err)
	}
	if probe.calls != 1 {
		t.Fatalf("delivery calls=%d", probe.calls)
	}
}

func TestWorkerOutboxConcurrentRecovery(t *testing.T) {
	t.Parallel()
	s, root, p := seedUndeliveredOutbox(t)
	if err := os.Remove(filepath.Join(root, ".weft", "daemon.db")); err != nil {
		t.Fatal(err)
	}
	// Open the daemon schema before racing ordinary delivery; startup-open
	// retries have separate coverage and are not a substitute for this race.
	_ = readOutboxEscalations(t, root)
	other, err := sqlite.New(filepath.Join(root, "escalate-crash.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, store := range []*sqlite.SQLiteStore{s, other} {
		wg.Add(1)
		go func(store *sqlite.SQLiteStore) {
			defer wg.Done()
			<-start
			errs <- deliverWorkerEscalation(context.Background(), store, p)
		}(store)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if rows := readOutboxEscalations(t, root); len(rows) != 1 {
		t.Fatalf("concurrent recovery created %d rows", len(rows))
	}
}

func TestWorkerOutboxStartupRetryAndPayloadRefusal(t *testing.T) {
	s, root, p := seedUndeliveredOutbox(t)
	logs := captureRecoveryLogs(t)
	constructRecoveryBackend(t, s, root)
	assertRecoveryLog(t, logs, p.PauseID, p.TaskID, root, "open escalation store")
	if outboxCount(t, s, false) != 1 {
		t.Fatal("failed delivery consumed intent")
	}
	if err := os.Remove(filepath.Join(root, ".weft", "daemon.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE pending_escalations SET payload_version=2`); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	constructRecoveryBackend(t, s, root)
	assertRecoveryLog(t, logs, p.PauseID, p.TaskID, root, "identity/version")
	if outboxCount(t, s, false) != 1 {
		t.Fatal("unsupported payload consumed")
	}
	if _, err := s.DB().Exec(`UPDATE pending_escalations SET payload_version=1`); err != nil {
		t.Fatal(err)
	}
	constructRecoveryBackend(t, s, root)
	if outboxCount(t, s, true) != 1 {
		t.Fatal("next backend start did not retry delivery")
	}
}

func TestWorkerOutboxRecordedRootSurvivesRebind(t *testing.T) {
	t.Parallel()
	s, boot := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, s, boot)
	registered := t.TempDir()
	if err := b.bindOwner("worker", registered, []string{"codex", "engine"}); err != nil {
		t.Fatal(err)
	}
	task := seedEscalateCrashTask(t, b, s, context.Background())
	reporter, event, err := b.escalationReporter(task.ID, outboxEvent())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(registered, ".weft", "daemon.db")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := b.bindOwner("another-worker", boot, []string{"codex", "engine"}); err != nil {
		t.Fatal(err)
	}
	if err := reporter.Escalate(context.Background(), task.ID, event); err == nil {
		t.Fatal("expected captured-root open failure")
	}
	rows, err := s.ListPendingEscalations(context.Background(), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ProjectRoot != registered {
		t.Fatalf("wrong captured root: %+v", rows)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := b.reconcileWorkerEscalations(); err != nil {
		t.Fatal(err)
	}
	if rows := readOutboxEscalations(t, registered); len(rows) != 1 {
		t.Fatalf("saved root got %d rows", len(rows))
	}
	if _, err := os.Stat(filepath.Join(boot, ".weft", "daemon.db")); !os.IsNotExist(err) {
		t.Fatalf("replay wrote boot root: %v", err)
	}
}
