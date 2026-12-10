package enqueue_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func poolIdentitySpec(t *testing.T, root string) mcp.LocalQueueSpec {
	t.Helper()
	spec := mcp.LocalQueueSpec{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID: "subject", TaskSpec: []byte(`{"prompt":"work"}`),
		RequiredEngine: "engine", ProjectRoot: root,
	}
	// Populate the planned input if present, without inventing absent fields.
	v := reflect.ValueOf(&spec).Elem()
	if key := v.FieldByName("AdmissionKey"); key.IsValid() && key.CanSet() && key.Kind() == reflect.String {
		key.SetString("pool-admission-key")
	}
	if run := v.FieldByName("Run"); run.IsValid() && run.CanAddr() {
		if err := json.Unmarshal([]byte(`{"run_id":"independent-run","placement":"pool","dispatched_at":"2026-10-01T00:00:00Z"}`), run.Addr().Interface()); err != nil {
			t.Fatal(err)
		}
	}
	return spec
}

// Named historical columns leave all future identity columns unresolved.
func seedPoolIdentityLegacyRow(t *testing.T, store *sqlite.SQLiteStore, status, generation string, now time.Time) string {
	t.Helper()
	const row = "legacy-queue-row"
	_, err := store.DB().ExecContext(t.Context(), `INSERT INTO task_queue
		(id,task_id,task_spec,status,project_root,leased_by,lease_generation,lease_expires_at)
		VALUES(?,?,?,?,?,?,?,?)`, row, "legacy-subject",
		[]byte(`{"task_spec":{"prompt":"historical work"},"required_engine":"engine"}`),
		status, "", "legacy-owner", generation, timefmt.Format(now.Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	return row
}
