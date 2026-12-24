package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

const environmentProblemSchemaVersion = releaseReviewRequestSchemaVersion + 1

// History survives deletion. A task leaving blocked permanently retires its
// pending reports, even if the same identifier is blocked again later.
const environmentTable = `CREATE TABLE run_environment_problems (
 root TEXT NOT NULL CHECK(root<>''),
 run_id TEXT NOT NULL CHECK(run_id<>''),
 attempt INTEGER NOT NULL CHECK(attempt>0),
 source TEXT NOT NULL CHECK(source IN ('worker','adhoc','coordinated')),
 execution_id TEXT NOT NULL CHECK(execution_id<>''),
 generation INTEGER NOT NULL CHECK(generation>0),
 operation TEXT NOT NULL CHECK(operation<>''),
 project_id TEXT NOT NULL CHECK(project_id<>''),
 task_id TEXT NOT NULL CHECK(task_id<>''),
 lifetime TEXT NOT NULL CHECK(lifetime<>''),
 kind TEXT NOT NULL CHECK(kind IN ('credential','tool_failure','missing_input','other')),
 detail TEXT NOT NULL CHECK(length(CAST(detail AS BLOB)) BETWEEN 1 AND 1024),
 occurred_at TEXT NOT NULL CHECK(occurred_at<>''),
 pending INTEGER NOT NULL CHECK(pending IN (0,1)),
 PRIMARY KEY(root,run_id,attempt)
) STRICT`
const environmentIndex = `CREATE INDEX run_environment_problems_pending ON run_environment_problems(root,pending,occurred_at,run_id,attempt)`
const retireEnvironmentProblems = ` BEGIN
 UPDATE run_environment_problems SET pending=0 WHERE task_id=OLD.id AND pending=1;
END`
const environmentClose = `CREATE TRIGGER environment_problems_close AFTER UPDATE OF status ON tasks
 WHEN OLD.status='blocked' AND NEW.status<>'blocked'` + retireEnvironmentProblems
const environmentDelete = `CREATE TRIGGER environment_problems_delete AFTER DELETE ON tasks` + retireEnvironmentProblems
const environmentProblemDDL = environmentTable + ";\n" + environmentIndex + ";\n" + environmentClose + ";\n" + environmentDelete + ";"

func init() {
	migrationSteps = append(migrationSteps, declareMigration(releaseReviewRequestSchemaVersion, environmentProblemSchemaVersion, migrateEnvironmentProblems, preservesTables))
}

func migrateEnvironmentProblems(tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='run_environment_problems')").Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.Exec(environmentProblemDDL); err != nil {
			return err
		}
	} else {
		// A restamped legacy store may have rebuilt tasks and lost both
		// table-bound triggers. Restore only that pair, never a partial set.
		from, err := storedSchemaVersion(context.Background(), tx)
		if err != nil {
			return err
		}
		if needsLegacyLifecycle(from) {
			var count int
			if err = tx.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name IN ('environment_problems_close','environment_problems_delete')").Scan(&count); err != nil {
				return err
			}
			if count == 0 {
				if _, err = tx.Exec(environmentClose + ";" + environmentDelete + ";"); err != nil {
					return err
				}
			}
		}
	}
	if err := verifyEnvironmentProblems(tx); err != nil {
		return err
	}
	return installDecisionMigrationFences(tx)
}

func verifyEnvironmentProblems(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	for name, want := range map[string]string{
		"run_environment_problems":         environmentTable,
		"run_environment_problems_pending": environmentIndex,
		"environment_problems_close":       environmentClose,
		"environment_problems_delete":      environmentDelete,
	} {
		var got string
		if err := q.QueryRow("SELECT sql FROM sqlite_schema WHERE name=?", name).Scan(&got); err != nil {
			return fmt.Errorf("verify %s: %w", name, err)
		}
		if normalizedDispatchDDL(got) != normalizedDispatchDDL(want) {
			return fmt.Errorf("incompatible %s definition", name)
		}
	}
	return nil
}
