package service

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func strictDBSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, n := range names {
		r, err := db.Query(`SELECT * FROM "` + strings.ReplaceAll(n, `"`, `""`) + `" ORDER BY rowid`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := r.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() {
			v := make([]any, len(cols))
			ptr := make([]any, len(cols))
			for i := range v {
				ptr[i] = &v[i]
			}
			if err := r.Scan(ptr...); err != nil {
				t.Fatal(err)
			}
			out[n] = append(out[n], fmt.Sprint(v))
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func TestAttestAmbiguousNewerReceiptNoWrites(t *testing.T) {
	for _, pair := range [][2]string{{`"content_evaluated":false`, `"content_evaluated":true`}, {`"version":1`, `"version":2`}, {`"kind":"design_structural_review"`, `"kind":"design_structural_review","Kind":"other"`}, {`"kind":"design_structural_review"`, `"Kind":"design_structural_review"`}, {`"content_evaluated":false`, `"content_evaluated":true,"Content_Evaluated":false`}, {`"status_transition":null`, `"status_transition":"approved","Status_Transition":null`}} {
		t.Run(pair[1], func(t *testing.T) {
			svc, store, task, design, c := attestationFixture(t, model.TaskStatusDesignReady)
			newer := attestationStructural(t, store, design, pluginreview.DispositionNeedsRevision)
			raw := strings.Replace(newer.EvidenceJSON, pair[0], pair[1], 1)
			if raw == newer.EvidenceJSON {
				t.Fatal("fixture did not mutate")
			}
			if _, err := store.DB().Exec("UPDATE review_results SET evidence_json=? WHERE id=?", raw, newer.ID); err != nil {
				t.Fatal(err)
			}
			before := strictDBSnapshot(t, store.DB())
			_, err := svc.Attest(t.Context(), c)
			requireAttestationRule(t, err, "structural_receipt_invalid")
			if after := strictDBSnapshot(t, store.DB()); !reflect.DeepEqual(before, after) {
				t.Fatalf("refusal changed persisted state for task %s", task.ID)
			}
		})
	}
}
