package sqlite

import (
	"database/sql"
	"fmt"
)

const workspaceSchemaDDL = `
CREATE TABLE IF NOT EXISTS workspaces (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL UNIQUE CHECK(length(trim(name)) > 0),
 description TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS workspace_assignments (
 id TEXT PRIMARY KEY,
 workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 UNIQUE(workspace_id, project_id)
);
CREATE INDEX IF NOT EXISTS idx_workspace_assignments_project ON workspace_assignments(project_id);
`

func migrateV45ToV46(tx *sql.Tx) error {
	if _, err := tx.Exec(workspaceSchemaDDL); err != nil {
		return fmt.Errorf("adding workspace entities: %w", err)
	}
	return nil
}
