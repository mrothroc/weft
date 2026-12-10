package sqlite

import (
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLeaseRootGoSQLAdmissionEquivalent(t *testing.T) {
	s := newTestStore(t)
	for _, acquired := range []string{"", "/root", "/other"} {
		for _, scope := range []string{"", "/root", "/other", "/root/child"} {
			want := acquired == "" || scope == "" || acquired == scope
			clause, args := leaseRootAdmission(acquired)
			query := `SELECT count(*) FROM (SELECT ? AS project_root)`
			values := []any{scope}
			if clause != "" {
				query += " WHERE " + clause
				values = append(values, args...)
			}
			var admitted int
			if err := s.DB().QueryRow(query, values...).Scan(&admitted); err != nil {
				t.Fatal(err)
			}
			if got := storage.LeaseRootAdmits(acquired, scope); got != want || (admitted == 1) != want {
				t.Fatalf("Go/SQL root rule differs: acquired=%q scope=%q Go=%t SQL=%d want=%t", acquired, scope, got, admitted, want)
			}
		}
	}
}
