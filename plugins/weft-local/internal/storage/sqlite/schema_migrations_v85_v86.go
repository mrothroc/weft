package sqlite

import (
	"database/sql"
	"fmt"
	"strings"
)

const designHistorySchemaVersion = environmentProblemSchemaVersion + 1

const designHistoryDDL = `
CREATE UNIQUE INDEX designs_current_task ON designs(task_id) WHERE retired=0;
`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(environmentProblemSchemaVersion, designHistorySchemaVersion, migrateDesignHistory, dropsOrRebuildsTables))
}

func migrateDesignHistory(tx *sql.Tx) error {
	var current bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('designs') WHERE name='retired')").Scan(&current); err != nil {
		return err
	}
	if !current {
		// The migration owner disables FK actions for this rebuild. Keep IDs and
		// timestamps unchanged so all existing review evidence remains valid.
		if _, err := tx.Exec(`CREATE TABLE _designs_rebuild ` + designTableDefinition + `;
 INSERT INTO _designs_rebuild(id,task_id,content,author,status,reviewed_at,created_at,updated_at)
 SELECT id,task_id,content,author,status,reviewed_at,created_at,updated_at FROM designs;
 DROP TABLE designs;
 ALTER TABLE _designs_rebuild RENAME TO designs;` + designHistoryDDL); err != nil {
			return err
		}
	}
	if err := verifyDesignHistory(tx); err != nil {
		return err
	}
	return installDecisionMigrationFences(tx)
}

// SQLite quotes the table name after ALTER TABLE RENAME. The definition
// and partial uniqueness must otherwise agree on fresh and upgraded stores.
func verifyDesignHistory(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var table, index string
	if err := q.QueryRow(`SELECT t.sql,i.sql FROM sqlite_schema t JOIN sqlite_schema i ON i.tbl_name=t.name
 WHERE t.type='table' AND t.name='designs' AND i.name='designs_current_task'`).Scan(&table, &index); err != nil {
		return fmt.Errorf("verify design history: %w", err)
	}
	_, body, _ := strings.Cut(table, "(")
	if normalizedDispatchDDL("("+body) != normalizedDispatchDDL(designTableDefinition) || normalizedDispatchDDL(index) != normalizedDispatchDDL(strings.TrimSuffix(strings.TrimSpace(designHistoryDDL), ";")) {
		return fmt.Errorf("incompatible design history schema")
	}
	return nil
}
