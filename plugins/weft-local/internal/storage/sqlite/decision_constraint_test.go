package sqlite

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func requireDecisionConflict(t *testing.T, err error) {
	t.Helper()
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire.Code != "CONFLICT" || wire.ErrorKind() != daemonproto.ErrorKindLifecycleConflict {
		t.Fatalf("expected typed decision conflict, got %v", err)
	}
}

func TestDecisionCreateUniqueConflict(t *testing.T) {
	f := selectionFixture(t)
	original := decisionRecord(t, f)
	if err := f.s.WithTx(t.Context(), func(s storage.Store) error {
		return s.(storage.DecisionRepository).CreateTaskDecision(t.Context(), original)
	}); err != nil {
		t.Fatal(err)
	}
	duplicate := original
	duplicate.Decision.ID = "another-decision"
	err := f.s.WithTx(t.Context(), func(s storage.Store) error {
		return s.(storage.DecisionRepository).CreateTaskDecision(t.Context(), duplicate)
	})
	requireDecisionConflict(t, err)
	var count int
	if err = f.s.DB().QueryRow(`SELECT count(*) FROM task_decision_revisions WHERE decision_id=?`, duplicate.Decision.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed create left a revision", err)
	}
}

func TestDecisionPublicationUniqueConflictPreservesReplay(t *testing.T) {
	f := selectionFixture(t)
	original := decisionRecord(t, f)
	another := original
	another.Decision.ID = "another-decision"
	another.Decision.OutcomeID = "another-outcome"
	receipt := publicationReceipt(t, original)
	collision := publicationReceipt(t, another)
	if err := f.s.WithTx(t.Context(), func(s storage.Store) error {
		repo := s.(storage.DecisionRepository)
		if err := repo.CreateTaskDecision(t.Context(), original); err != nil {
			return err
		}
		if err := repo.CreateTaskDecision(t.Context(), another); err != nil {
			return err
		}
		return repo.PutDecisionPublication(t.Context(), receipt)
	}); err != nil {
		t.Fatal(err)
	}
	err := f.s.WithTx(t.Context(), func(s storage.Store) error {
		return s.(storage.DecisionRepository).PutDecisionPublication(t.Context(), collision)
	})
	requireDecisionConflict(t, err)
	if err = f.s.WithTx(t.Context(), func(s storage.Store) error {
		repo := s.(storage.DecisionRepository)
		if err := repo.PutDecisionPublication(t.Context(), receipt); err != nil {
			return err
		}
		got, err := repo.ReadDecisionPublication(t.Context(), receipt.ProviderNamespace, receipt.OutcomeID)
		if err == nil && !reflect.DeepEqual(got, receipt) {
			t.Fatal("exact replay replaced publication receipt")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionSettlementUniqueConflictPreservesReplay(t *testing.T) {
	f := selectionFixture(t)
	record := decisionRecord(t, f)
	receipt := settlementReceipt(t, record)
	resolved := record
	resolved.Decision.Revision = receipt.Resolution.Revision
	resolved.Decision.ResolvedAt = &receipt.Resolution.ResolvedAt
	resolved.Decision.Answer = receipt.Resolution.Answer
	resolved.Decision.ResolvedBy = receipt.Resolution.ResolvedBy
	resolved.Decision.ConsumptionState = "settled"
	if err := f.s.WithTx(t.Context(), func(s storage.Store) error {
		repo := s.(storage.DecisionRepository)
		if err := repo.CreateTaskDecision(t.Context(), record); err != nil {
			return err
		}
		return repo.ReplaceTaskDecision(t.Context(), record.Decision.Revision, resolved)
	}); err != nil {
		t.Fatal(err)
	}
	// The ordinary exact replay path reads before INSERT. Inject a competing row
	// at the INSERT boundary to exercise the actual SQLite uniqueness refusal.
	if _, err := f.s.DB().Exec(`CREATE TRIGGER collide_settlement BEFORE INSERT ON decision_settlement_receipts BEGIN
 INSERT INTO decision_settlement_receipts(authority_id,scope,admission_key,run_id,effect_id,receipt)
 VALUES(NEW.authority_id,NEW.scope,NEW.admission_key,NEW.run_id,NEW.effect_id,NEW.receipt);
 END`); err != nil {
		t.Fatal(err)
	}
	err := f.s.WithTx(t.Context(), func(s storage.Store) error {
		return s.(storage.DecisionRepository).PutDecisionSettlement(t.Context(), receipt)
	})
	requireDecisionConflict(t, err)
	if _, err = f.s.DB().Exec(`DROP TRIGGER collide_settlement`); err != nil {
		t.Fatal(err)
	}
	if err = f.s.WithTx(t.Context(), func(s storage.Store) error {
		repo := s.(storage.DecisionRepository)
		for range 2 {
			if err := repo.PutDecisionSettlement(t.Context(), receipt); err != nil {
				return err
			}
		}
		got, err := repo.ReadDecisionSettlement(t.Context(), receipt.Binding, receipt.EffectID)
		if err == nil && !reflect.DeepEqual(got, receipt) {
			t.Fatal("exact replay replaced settlement receipt")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionCreatePreservesOtherStorageErrors(t *testing.T) {
	f := selectionFixture(t)
	record := decisionRecord(t, f)
	if _, err := f.s.DB().Exec(`CREATE TRIGGER refuse_decision BEFORE INSERT ON task_decisions BEGIN SELECT RAISE(ABORT,'fixture storage failure'); END`); err != nil {
		t.Fatal(err)
	}
	err := f.s.WithTx(t.Context(), func(s storage.Store) error {
		return s.(storage.DecisionRepository).CreateTaskDecision(t.Context(), record)
	})
	var wire *transport.ProtocolError
	if err == nil || errors.As(err, &wire) || !strings.Contains(err.Error(), "fixture storage failure") {
		t.Fatal("non-unique storage error was not preserved", err)
	}
}
