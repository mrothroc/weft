package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func decisionRecord(t *testing.T, f *decisionSelectionFixture) storage.DecisionRecord {
	t.Helper()
	source := daemonproto.OutsideDecisionSourceFromWorker(f.p.Authority.Worker.Source)
	return storage.DecisionRecord{ProviderNamespace: f.p.ExpectedProviderNamespace, RepoRoot: f.s.projectRoot, Source: &source, Decision: daemonproto.OutsideDecisionView{ID: "native-decision", EntityRef: f.grant.TaskID, Revision: "revision-original", Origin: "run", OutcomeID: f.p.OutcomeID, Question: "Choose a path", Options: []string{"retry", "inspect"}, Metadata: map[string]string{"attribution": "original", "detail": "retained"}, CreatedAt: time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC), ExecutorName: "engine", ContextSummary: "original context", WorktreePath: f.s.projectRoot + "/workspace", ConsumptionState: "unclaimed"}}
}
func publicationReceipt(t *testing.T, r storage.DecisionRecord) daemonproto.OutsideDecisionPublicationReceipt {
	t.Helper()
	digest, err := daemonproto.OutsideDecisionSourceDigest(*r.Source)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.OutsideDecisionPublicationReceipt{Version: 1, ReceiptID: "publication-receipt", ProviderNamespace: r.ProviderNamespace, OutcomeID: r.Decision.OutcomeID, SelectedEventID: "selected-fixture", EntityRef: r.Decision.EntityRef, DecisionID: r.Decision.ID, DecisionRevision: r.Decision.Revision, RequestDigest: digest, AcknowledgedAt: r.Decision.CreatedAt, SourceBindingDigest: digest}
}
func settlementReceipt(t *testing.T, r storage.DecisionRecord) daemonproto.DispatchSettlementReceipt {
	t.Helper()
	raw, err := os.ReadFile("../../../../../core/plugin/daemonproto/settlementtest/testdata/digest_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Fixtures struct {
			Binding daemonproto.DispatchLifecycleBinding  `json:"binding"`
			Command daemonproto.DispatchSettlementCommand `json:"settlement_command"`
		} `json:"fixtures"`
	}
	if err = json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	b, c := corpus.Fixtures.Binding, corpus.Fixtures.Command
	b.TaskID = r.Decision.EntityRef
	b.EscalationID = r.Decision.ID
	b.RepoRoot = r.RepoRoot
	c.EscalationRevision = r.Decision.Revision
	digest, err := daemonproto.DispatchSettlementCommandDigest(b, c)
	if err != nil {
		t.Fatal(err)
	}
	now := r.Decision.CreatedAt.Add(time.Minute)
	return daemonproto.DispatchSettlementReceipt{Version: 1, Binding: b, EffectID: "resolve-effect", Kind: "resolve", CommandDigest: digest, AppliedGeneration: "1", Result: "applied", AcknowledgedAt: now, Command: c, Resolution: daemonproto.DispatchSettlementResolution{EscalationID: b.EscalationID, TaskID: b.TaskID, PreviousRevision: c.EscalationRevision, Revision: "resolved-revision", Answer: c.Answer, ResolvedBy: c.Actor, ResolvedAt: now}}
}
func TestDecisionRepositoryAtomicEvidenceAndRetention(t *testing.T) {
	f := selectionFixture(t)
	record := decisionRecord(t, f)
	publication := publicationReceipt(t, record)
	settlement := settlementReceipt(t, record)
	if _, ok := any(f.s).(storage.DecisionRepository); ok {
		t.Fatal("root store exposes transaction-only mutation port")
	}
	write := func(scoped storage.Store) error {
		repo := scoped.(storage.DecisionRepository)
		if err := repo.CreateTaskDecision(t.Context(), record); err != nil {
			return err
		}
		return repo.PutDecisionPublication(t.Context(), publication)
	}
	aborted := errors.New("abort transaction")
	if err := f.s.WithTx(t.Context(), func(scoped storage.Store) error {
		if err := write(scoped); err != nil {
			return err
		}
		return aborted
	}); !errors.Is(err, aborted) {
		t.Fatal(err)
	}
	for _, table := range []string{"task_decisions", "decision_publication_receipts"} {
		var count int
		if err := f.s.DB().QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("partial publication evidence", table, err)
		}
	}
	if err := f.s.WithTx(t.Context(), write); err != nil {
		t.Fatal(err)
	}
	next := record
	next.Decision.Revision = settlement.Resolution.Revision
	next.Decision.ResolvedAt = &settlement.Resolution.ResolvedAt
	next.Decision.Answer = settlement.Resolution.Answer
	next.Decision.ResolvedBy = settlement.Resolution.ResolvedBy
	next.Decision.ConsumptionState = "settled"
	resolve := func(scoped storage.Store) error {
		repo := scoped.(storage.DecisionRepository)
		if err := repo.ReplaceTaskDecision(t.Context(), record.Decision.Revision, next); err != nil {
			return err
		}
		return repo.PutDecisionSettlement(t.Context(), settlement)
	}
	if err := f.s.WithTx(t.Context(), func(scoped storage.Store) error {
		if err := resolve(scoped); err != nil {
			return err
		}
		return aborted
	}); !errors.Is(err, aborted) {
		t.Fatal(err)
	}
	if err := f.s.WithTx(t.Context(), func(scoped storage.Store) error {
		repo := scoped.(storage.DecisionRepository)
		got, err := repo.ReadTaskDecision(t.Context(), record.Decision.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, record) {
			t.Fatal("rollback changed rich decision", got)
		}
		_, err = repo.ReadDecisionSettlement(t.Context(), settlement.Binding, settlement.EffectID)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("settlement receipt survived rollback", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.WithTx(t.Context(), resolve); err != nil {
		t.Fatal(err)
	}
	// Native receipt storage is not wired to current task or queue lifecycles.
	var status string
	if err := f.s.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, f.grant.RowID).Scan(&status); err != nil || status != "leased" {
		t.Fatal("inactive repository changed production queue", err)
	}
	if _, err := f.s.DB().Exec(`DELETE FROM task_queue WHERE id=?`, f.grant.RowID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DB().Exec(`DELETE FROM tasks WHERE id=?`, f.grant.TaskID); err != nil {
		t.Fatal(err)
	}
	verify := func(scoped storage.Store) error {
		repo := scoped.(storage.DecisionRepository)
		got, err := repo.ReadTaskDecision(t.Context(), record.Decision.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, next) {
			t.Fatal("rich resolved record not preserved", got)
		}
		if err = repo.ReplaceTaskDecision(t.Context(), record.Decision.Revision, record); err == nil {
			t.Fatal("stale revision accepted")
		}
		if err = repo.ReplaceTaskDecision(t.Context(), next.Decision.Revision, record); err == nil {
			t.Fatal("used revision became valid again")
		}
		for range 2 {
			if err = repo.PutDecisionPublication(t.Context(), publication); err != nil {
				return err
			}
			if err = repo.PutDecisionSettlement(t.Context(), settlement); err != nil {
				return err
			}
		}
		p, err := repo.ReadDecisionPublication(t.Context(), publication.ProviderNamespace, publication.OutcomeID)
		if err != nil {
			return err
		}
		q, err := repo.ReadDecisionSettlement(t.Context(), settlement.Binding, settlement.EffectID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(p, publication) || !reflect.DeepEqual(q, settlement) {
			t.Fatal("original receipt replaced")
		}
		changed := publication
		changed.ReceiptID = "changed-receipt"
		if err = repo.PutDecisionPublication(t.Context(), changed); err == nil {
			t.Fatal("changed publication replay accepted")
		}
		altered := settlement
		altered.AppliedGeneration = "2"
		if err = repo.PutDecisionSettlement(t.Context(), altered); err == nil {
			t.Fatal("changed settlement replay accepted")
		}
		return nil
	}
	if err := f.s.WithTx(t.Context(), verify); err != nil {
		t.Fatal(err)
	}
	path, root := f.s.dbPath, f.s.projectRoot
	if err := f.s.Close(); err != nil {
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
	if err = reopened.WithTx(t.Context(), verify); err != nil {
		t.Fatal(err)
	}
}
