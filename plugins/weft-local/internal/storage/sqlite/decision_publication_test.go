package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type publicationWriter interface {
	PublishDecision(context.Context, storage.Store, daemonproto.OutsideDecisionPublishParams, func(context.Context, storage.Store, executor.EscalationEvent) error) (daemonproto.OutsideDecisionPublishResult, error)
}

func publicationCandidate(t *testing.T, f *decisionSelectionFixture) daemonproto.OutsideDecisionPublishParams {
	t.Helper()
	payload, err := json.Marshal(executor.EscalationEvent{TaskID: f.grant.TaskID, Reason: "HUMAN_REVIEW_REQUESTED", Question: "Which path?", Options: []string{"retry"}, Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	source := daemonproto.OutsideDecisionSourceFromWorker(f.p.Authority.Worker.Source)
	p := daemonproto.OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: f.p.ExpectedProviderNamespace, Authority: f.p.Authority, OutcomeID: f.p.OutcomeID, SelectedEventID: f.p.Event.EventID, Payload: payload}
	p.RequestDigest, err = daemonproto.OutsideDecisionPublicationDigest(source, p.OutcomeID, p.SelectedEventID, p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := executor.DecodeOutsideDecisionSelected(f.p.Event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected.RequestDigest = p.RequestDigest
	f.p.Event.Payload, err = json.Marshal(selected)
	if err != nil {
		t.Fatal(err)
	}
	f.p.PublicationDigest = p.RequestDigest
	f.p.EventDigest, err = daemonproto.OutsideDecisionEventDigest(f.p.Event)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func publicationPause(ctx context.Context, tx storage.Store, event executor.EscalationEvent) error {
	task, err := tx.GetTask(ctx, event.TaskID)
	if err != nil {
		return err
	}
	_, err = tx.(storage.EscalationPauseStore).PauseForEscalation(ctx, event.TaskID, auditedPatch{status: model.TaskStatusEscalated, expected: &task.UpdatedAt, audit: storage.TaskLifecycleAudit{WriteStatusHistory: true, ChangedBy: "owner", ChangeReason: &event.Reason}}, nil)
	return err
}
func TestDecisionPublicationNativeAtomicRecovery(t *testing.T) {
	f := selectionFixture(t)
	writer, ok := any(f.l).(publicationWriter)
	if !ok {
		t.Fatal("native publication ingress is missing")
	}
	p := publicationCandidate(t, f)
	if _, err := writer.PublishDecision(f.ctx, f.s, p, publicationPause); err == nil {
		t.Fatal("unselected publication accepted")
	}
	if _, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("pause failed")
	if _, err := writer.PublishDecision(f.ctx, f.s, p, func(context.Context, storage.Store, executor.EscalationEvent) error { return failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	var n int
	if err := f.s.DB().QueryRow(`SELECT count(*) FROM task_decisions`).Scan(&n); err != nil || n != 0 {
		t.Fatal("partial publication", n, err)
	}
	if _, err := f.s.DB().Exec(`CREATE TRIGGER refuse_publication BEFORE INSERT ON decision_publication_receipts BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.PublishDecision(f.ctx, f.s, p, publicationPause); err == nil {
		t.Fatal("failed receipt acknowledged")
	}
	taskBefore, err := f.s.GetTask(t.Context(), f.grant.TaskID)
	if err != nil || taskBefore.Status != model.TaskStatusTodo {
		t.Fatal("pause escaped rollback", taskBefore, err)
	}
	var queueBefore string
	if err = f.s.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, f.grant.RowID).Scan(&queueBefore); err != nil || queueBefore != "leased" {
		t.Fatal("queue escaped rollback", queueBefore, err)
	}
	if err = f.s.DB().QueryRow(`SELECT count(*) FROM task_status_log WHERE task_id=?`, f.grant.TaskID).Scan(&n); err != nil || n != 0 {
		t.Fatal("audit escaped rollback", n, err)
	}
	if _, err = f.s.DB().Exec(`DROP TRIGGER refuse_publication`); err != nil {
		t.Fatal(err)
	}
	first, err := writer.PublishDecision(f.ctx, f.s, p, publicationPause)
	if err != nil {
		t.Fatal(err)
	}
	again, err := writer.PublishDecision(f.ctx, f.s, p, func(context.Context, storage.Store, executor.EscalationEvent) error {
		t.Fatal("replayed effect")
		return nil
	})
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatal("exact replay", err)
	}
	task, err := f.s.GetTask(t.Context(), f.grant.TaskID)
	if err != nil || task.Status != model.TaskStatusEscalated {
		t.Fatal(task, err)
	}
	var status string
	if err = f.s.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, f.grant.RowID).Scan(&status); err != nil || status != "failed" {
		t.Fatal(status, err)
	}
	if err = f.s.DB().QueryRow(`SELECT count(*) FROM pending_escalations`).Scan(&n); err != nil || n != 0 {
		t.Fatal("legacy outbox written", n, err)
	}
}

// PublicationFixtureForTest supplies real captured native authority to the
// external protocol driver without giving production code a fixture bypass.
func PublicationFixtureForTest(t *testing.T) (*DecisionContextStore, *SQLiteTaskLeaser, daemonproto.OutsideDecisionPublishParams, daemonproto.OutsideDecisionSelectionAuthorizeParams, context.Context) {
	f := selectionFixture(t)
	p := publicationCandidate(t, f)
	return f.s.DecisionContextStore(), f.l, p, f.p, f.ctx
}

func TestDecisionPublicationHistoryRetainedAndIndependentlyAuthorized(t *testing.T) {
	f := selectionFixture(t)
	p := publicationCandidate(t, f)
	if _, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); err != nil {
		t.Fatal(err)
	}
	first, err := f.l.PublishDecision(f.ctx, f.s, p, publicationPause)
	if err != nil {
		t.Fatal(err)
	}
	source := daemonproto.OutsideDecisionSourceFromWorker(p.Authority.Worker.Source)
	request := daemonproto.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: source}, OutcomeID: p.OutcomeID, RequestDigest: p.RequestDigest}
	auth := &historyReader{err: errors.New("read refused")}
	f.trace.Reset(nil)
	if _, err = f.s.ReadDecisionPublication(t.Context(), request, auth); !errors.Is(err, auth.err) || len(f.trace.Statements()) != 0 {
		t.Fatal("read before independent authority", err)
	}
	for _, query := range []string{`DELETE FROM task_queue WHERE task_id=?`, `DELETE FROM tasks WHERE id=?`} {
		if _, err = f.s.DB().Exec(query, f.grant.TaskID); err != nil {
			t.Fatal(err)
		}
	}
	path, root := f.s.dbPath, f.s.projectRoot
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	out, err := reopened.ReadDecisionPublication(t.Context(), request, &historyReader{})
	if err != nil || !out.Found || !reflect.DeepEqual(out.Receipts[0], first.Receipt) {
		t.Fatal("historical receipt lost", out, err)
	}
	request.Reader.Source.Attempt++
	if _, err = reopened.ReadDecisionPublication(t.Context(), request, &historyReader{}); err == nil {
		t.Fatal("changed source accepted")
	}
}
func TestDecisionPublicationSelectedOnlyAfterExpiry(t *testing.T) {
	f := selectionFixture(t)
	p := publicationCandidate(t, f)
	authorized, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p)
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Add(int64(2 * time.Minute))
	if _, err = f.l.PublishDecision(f.ctx, f.s, p, publicationPause); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("expired publication accepted", err)
	}
	out, err := f.s.ReadDecisionSelection(t.Context(), selectionRead(f.p, authorized.Receipt), &historyReader{})
	if err != nil || !out.Found {
		t.Fatal("selected evidence lost", err)
	}
	receipt, err := f.s.ReadDecisionPublication(t.Context(), daemonproto.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: authorized.Receipt.Source}, OutcomeID: p.OutcomeID, RequestDigest: p.RequestDigest}, &historyReader{})
	if err != nil || receipt.Found {
		t.Fatal("invented confirmation", receipt, err)
	}
}
