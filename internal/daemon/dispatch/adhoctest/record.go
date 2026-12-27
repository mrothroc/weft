//go:build unix

package adhoctest

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// ReadRunState reads the persisted record independently of the dispatch result.
func ReadRunState(t *testing.T, root, id string) executor.RunState {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err = db.QueryRow(`SELECT state_json FROM run_states WHERE run_id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var state executor.RunState
	if err = json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	return state
}
