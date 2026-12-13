package sqlite

// DIAGNOSTIC: do not merge.
//
// Round-2 instrumentation for the early-SQLITE_BUSY investigation. The CI
// failure lands in verifyOwnerSchemas, but the released-migration guard hashes
// schema_migrations_v61_v62.go, v63_v64.go and v66_v67.go, so these are
// behavioral replicas of verifyOwnerSchemas, verifyAdhocReferenceSchema,
// verifyDecisionClaimSchema, ensureDecisionClaimTriggers and
// checkDispatchSchema with a diag-step label on every statement. verifySchemaVersion
// calls diagVerifyOwnerSchemas instead of verifyOwnerSchemas; the originals are
// untouched. Behavior is otherwise identical.

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func (s *SQLiteStore) diagVerifyOwnerSchemas() error {
	if err := s.diagVerifyAdhocReferenceSchema(); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("diagVerifyOwnerSchemas.verifyAdhocReferenceSchema", s.db, err)
	}
	if err := s.diagVerifyDecisionClaimSchema(); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("diagVerifyOwnerSchemas.verifyDecisionClaimSchema", s.db, err)
	}
	return nil
}

func (s *SQLiteStore) diagVerifyAdhocReferenceSchema() (err error) {
	// DIAGNOSTIC: do not merge -- snapshot the connection before Begin and time
	// the Begin wait so a BUSY that ends before the deadline explains itself.
	pre := diagCaptureBeforeBegin(s.db)
	beginStart := time.Now()
	tx, err := s.db.Begin()
	beginWait := time.Since(beginStart)
	if err != nil {
		// DIAGNOSTIC: do not merge
		return diagBeginError("diagVerifyAdhocReferenceSchema.begin", s.db, pre, err, beginWait)
	}
	w := &diagTxWrites{}
	defer func() {
		// DIAGNOSTIC: do not merge
		err = errors.Join(err, diagStepTxW("diagVerifyAdhocReferenceSchema.rollback", w, tx.Rollback()))
	}()
	if err = s.diagVerifyDispatchSchema(tx, "diagVerifyAdhocReferenceSchema.dispatch", w, adhocReferenceTablesDDL, adhocEffectTriggersDDL); err != nil {
		return fmt.Errorf("ad hoc reference recovery required: %w", err)
	}
	var legacy int
	if err = tx.QueryRow(`SELECT count(*) FROM adhoc_task_guards WHERE issuer_epoch='' OR lease_token<>'' OR authority_locator<>''`).Scan(&legacy); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepTxW("diagVerifyAdhocReferenceSchema.adhocTaskGuardsCount", w, err)
	}
	if legacy != 0 {
		return daemonproto.ErrorWithKind("CONFLICT", "ad hoc recovery required: drain reservations with the previous host and provider before upgrade", "adhoc_reference_legacy_recovery_required")
	}
	return nil
}

func (s *SQLiteStore) diagVerifyDecisionClaimSchema() (err error) {
	// DIAGNOSTIC: do not merge
	pre := diagCaptureBeforeBegin(s.db)
	beginStart := time.Now()
	tx, err := s.db.Begin()
	beginWait := time.Since(beginStart)
	if err != nil {
		// DIAGNOSTIC: do not merge
		return diagBeginError("diagVerifyDecisionClaimSchema.begin", s.db, pre, err, beginWait)
	}
	w := &diagTxWrites{}
	defer func() {
		// DIAGNOSTIC: do not merge. Surface a rollback failure only when the
		// function is already failing, so a successful commit's ErrTxDone stays
		// ignored exactly as before.
		if rbErr := tx.Rollback(); err != nil && rbErr != nil {
			err = errors.Join(err, diagStepTxW("diagVerifyDecisionClaimSchema.rollback", w, rbErr))
		}
	}()
	if err = s.diagVerifyDispatchSchema(tx, "diagVerifyDecisionClaimSchema.dispatch", w, decisionClaimsDDL, ""); err != nil {
		return err
	}
	if err = s.diagEnsureDecisionClaimTriggers(tx, w); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepTxW("diagVerifyDecisionClaimSchema.commit", w, err)
	}
	return nil
}

func (s *SQLiteStore) diagEnsureDecisionClaimTriggers(tx *sql.Tx, w *diagTxWrites) error {
	for _, trigger := range decisionClaimTriggers {
		_, tail, _ := strings.Cut(trigger, " ON ")
		table := strings.Fields(tail)[0]
		var present int
		if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&present); err != nil {
			// DIAGNOSTIC: do not merge
			return diagStepTxW("diagEnsureDecisionClaimTriggers.tablePresent."+table, w, err)
		}
		if present == 0 {
			continue
		}
		if err := s.diagEnsureDispatchSchema(tx, "diagEnsureDecisionClaimTriggers.trigger."+table, w, "", trigger); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLiteStore) diagVerifyDispatchSchema(tx *sql.Tx, prefix string, w *diagTxWrites, tables, trigger string) error {
	return s.diagCheckDispatchSchema(tx, prefix, w, tables, trigger, false)
}

func (s *SQLiteStore) diagEnsureDispatchSchema(tx *sql.Tx, prefix string, w *diagTxWrites, tables, trigger string) error {
	return s.diagCheckDispatchSchema(tx, prefix, w, tables, trigger, true)
}

// diagCheckDispatchSchema replicates checkDispatchSchema with a label on the
// sqlite_master read, the install branch (which executes a CREATE statement),
// and the incompatibility branch. w records writes that already completed.
func (s *SQLiteStore) diagCheckDispatchSchema(tx *sql.Tx, prefix string, w *diagTxWrites, tables, trigger string, install bool) error {
	statements := strings.Split(tables, ";")
	statements = append(statements, strings.TrimSuffix(strings.TrimSpace(trigger), ";"))
	for _, statement := range statements {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		fields := strings.Fields(statement)
		kind, name := strings.ToLower(fields[1]), fields[2]
		if fields[1] == "UNIQUE" {
			kind, name = "index", fields[3]
		}
		label := fmt.Sprintf("%s.%s.%s", prefix, kind, name)
		var actual string
		err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type=? AND name=?`, kind, name).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			if !install {
				// DIAGNOSTIC: do not merge
				return diagStepTxW(label+".read-missing", w, fmt.Errorf("missing protocol receipt schema: %s", name))
			}
			// DIAGNOSTIC: do not merge -- install branch: this executes the
			// CREATE statement and is the only write checkDispatchSchema makes.
			if _, err := tx.Exec(statement); err != nil {
				return diagStepTxW(label+".install-create", w, fmt.Errorf("install dispatch lifecycle schema: %w", err))
			}
			w.note(kind, name)
		} else if err != nil {
			// DIAGNOSTIC: do not merge
			return diagStepTxW(label+".read", w, err)
		} else if normalizedDispatchDDL(actual) != normalizedDispatchDDL(statement) {
			// DIAGNOSTIC: do not merge
			return diagStepTxW(label+".incompatible", w, fmt.Errorf("incompatible dispatch lifecycle schema: %s", name))
		}
	}
	return nil
}
