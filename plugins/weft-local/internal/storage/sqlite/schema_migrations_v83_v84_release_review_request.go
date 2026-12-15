package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// releaseReviewRequestSchemaVersion is this step's schema head. It adds the
// canonical V1 request JSON to each per-reviewer release-review attempt so a
// pending request can be reconstructed from storage. It derives from the
// predecessor constant so a renumber cannot leave a literal behind.
const releaseReviewRequestSchemaVersion = continuationSchemaVersion + 1

// releaseReviewRequestColumnDDL is the nullable column holding the canonical
// V1 request JSON. Rows admitted before this step keep NULL: their scope is
// unknown, never guessed.
const releaseReviewRequestColumnDDL = `request_json TEXT`

// currentReleaseReviewAttemptsTableDDL composes the live release_review_attempts
// shape from the released v82 DDL plus the column this step appends. It mirrors
// currentProcessHoldSchemaDDL for a table extended by a later ALTER step, so a
// fresh store and an upgraded store are compared against the same shape.
func currentReleaseReviewAttemptsTableDDL() string {
	return strings.Replace(releaseReviewAttemptsTableDDL, "\n)", "\n, "+releaseReviewRequestColumnDDL+")", 1)
}

func init() {
	migrationSteps = append(migrationSteps, declareMigration(releaseReviewRequestSchemaVersion-1, releaseReviewRequestSchemaVersion, migrateReleaseReviewRequest, preservesTables))
}

// migrateReleaseReviewRequest adds request_json once. A restamped store may
// already carry the successor column; that shape is validated exactly rather
// than altered again.
func migrateReleaseReviewRequest(tx *sql.Tx) error {
	exists, err := tableColumnExists(tx, "release_review_attempts", "request_json")
	if err != nil {
		return fmt.Errorf("inspect release_review_attempts.request_json: %w", err)
	}
	if !exists {
		if _, err := tx.Exec("ALTER TABLE release_review_attempts ADD COLUMN " + releaseReviewRequestColumnDDL); err != nil {
			return fmt.Errorf("add release_review_attempts.request_json: %w", err)
		}
	}
	return verifyReleaseReviewRequestColumn(tx)
}

// verifyReleaseReviewRequestColumn refuses a divergent successor. The column
// must be exactly TEXT, nullable and without a default, so a restamped store
// with a different shape is rejected instead of silently accepted.
func verifyReleaseReviewRequestColumn(tx *sql.Tx) error {
	var colType string
	var notNull int
	var dflt sql.NullString
	var pk int
	err := tx.QueryRow(`SELECT type, "notnull", dflt_value, pk FROM pragma_table_info('release_review_attempts') WHERE name='request_json'`).Scan(&colType, &notNull, &dflt, &pk)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("release_review_attempts.request_json is missing")
	}
	if err != nil {
		return fmt.Errorf("read release_review_attempts.request_json: %w", err)
	}
	if !strings.EqualFold(colType, "TEXT") || notNull != 0 || dflt.Valid || pk != 0 {
		return fmt.Errorf("incompatible release_review_attempts.request_json column (type=%q notnull=%d default=%q pk=%d)", colType, notNull, dflt.String, pk)
	}
	return nil
}

// ensureReleaseReviewSuccessorReplay reports whether a restamped store already
// carries the known v84 successor shape. It never installs anything and never
// changes DDL. It mirrors ensureProcessHoldSuccessorReplay so the released
// v81->v82 step tolerates the request_json column added by this later step.
func ensureReleaseReviewSuccessorReplay(tx *sql.Tx) (bool, error) {
	var attemptsDDL string
	err := tx.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name='release_review_attempts'`).Scan(&attemptsDDL)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if normalizedDispatchDDL(attemptsDDL) != normalizedDispatchDDL(currentReleaseReviewAttemptsTableDDL()) {
		return false, nil
	}
	if err := verifyReleaseReviewRequestSchema(tx); err != nil {
		return false, err
	}
	return true, nil
}

// verifyReleaseReviewRequestSchema validates the complete known successor shape
// on a restamped store: both release-review tables in their v84 form.
func verifyReleaseReviewRequestSchema(q interface {
	QueryRow(string, ...any) *sql.Row
}) error {
	for _, table := range []struct {
		name string
		ddl  string
	}{
		{"release_review_attempts", currentReleaseReviewAttemptsTableDDL()},
		{"release_review_decisions", releaseReviewDecisionsTableDDL},
	} {
		var ddl string
		if err := q.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name=?`, table.name).Scan(&ddl); err != nil {
			return err
		}
		if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(table.ddl) {
			return fmt.Errorf("incompatible %s table; restore a compatible local store", table.name)
		}
	}
	return nil
}
