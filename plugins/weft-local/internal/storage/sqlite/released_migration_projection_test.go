package sqlite

import (
	"go/format"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Project the storage owner's new admission scaffolding out of the historical
// v69 pin. The released SQL, old step order, and transaction body outside the
// named seams still have to hash to the original manifest.
func releasedMigrationRegistrySource(t *testing.T, source string) []byte {
	t.Helper()
	sub := func(from, to string) {
		t.Helper()
		if strings.Count(source, from) != 1 {
			t.Fatalf("released registry projection expected one occurrence of %q", from)
		}
		source = strings.Replace(source, from, to, 1)
	}
	sub("	return storedSchemaVersion(context.Background(), s.db)\n}\n\nfunc storedSchemaVersion(ctx context.Context, q querier) (int, error) {\n", "")
	sub("err := q.QueryRowContext(ctx,\n", "err := s.db.QueryRow(\n")
	from := strings.Index(source, "// verifySchemaVersion")
	to := strings.Index(source, "// weftLocalTaskStatusLogColumns")
	if from < 0 || to <= from {
		t.Fatal("released registry version-verifier seam missing")
	}
	historicalVerifier, err := os.ReadFile("testdata/released_schema_v69_version_verifier.txt")
	if err != nil {
		t.Fatal(err)
	}
	source = source[:from] + string(historicalVerifier) + source[to:]
	sub("	return s.verifyLineageOn(context.Background(), s.db)\n}\n\nfunc (s *SQLiteStore) verifyLineageOn(ctx context.Context, q querier) error {\n", "")
	sub("dbTableColumnsOn(ctx, q, \"task_status_log\")", "dbTableColumns(s.db, \"task_status_log\")")
	sub("	return dbTableColumnsOn(context.Background(), db, table)\n}\n\nfunc dbTableColumnsOn(ctx context.Context, q querier, table string) ([]string, error) {\n", "")
	sub("rows, err := q.QueryContext(ctx, ", "rows, err := db.Query(")
	sub("	effect migrationTableEffect\n", "")
	sub("	declareMigration(69, 70, migrateV69ToV70, preservesTables),", "")
	sub("       // retained process custody\n", "")
	source = regexp.MustCompile(`declareMigration\(([0-9]+, [0-9]+, [[:word:]]+), (preservesTables|dropsOrRebuildsTables)\)`).ReplaceAllString(source, "{$1}")
	sub("from int, opens ...schemaMigrationOpen", "from int")
	for _, seam := range []string{"migration admission context", "reserved migration admission", "deferred migration work"} {
		open, close := "\t// BEGIN "+seam+"\n", "\t// END "+seam+"\n"
		left, right := strings.Index(source, open), strings.Index(source, close)
		if left < 0 || right <= left {
			t.Fatalf("released registry seam %q missing", seam)
		}
		replacement := ""
		if seam == "migration admission context" {
			replacement = "\tctx := context.Background()\n"
		} else {
			close += "\n"
		}
		source = source[:left] + replacement + source[right+len(close):]
	}
	sub("conn.ExecContext(context.WithoutCancel(ctx), ", "conn.ExecContext(ctx, ")
	sub("runSchemaPreparation(tx, from)", "preparePreDispatchMigration(tx, from)")
	formatted, err := format.Source([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return formatted
}

// The read-only history verifier now shares its logic across the pool and the
// reserved migration transaction. Put it back at its released source location
// for the per-file hash, including its original query API spelling.
func releasedSchedulerMigrationSource(t *testing.T, source string) []byte {
	t.Helper()
	data, err := os.ReadFile("schema_migration_admission.go")
	if err != nil {
		t.Fatal(err)
	}
	_, verifier, ok := strings.Cut(string(data), "// verifySchedulerReservationHistory runs")
	if !ok {
		t.Fatal("scheduler history verifier missing")
	}
	verifier = "// verifySchedulerReservationHistory runs" + verifier
	verifier = strings.Replace(verifier, "verifySchedulerReservationHistoryOn(ctx context.Context, q querier)", "verifySchedulerReservationHistory()", 1)
	verifier = strings.ReplaceAll(verifier, "q.QueryRowContext(ctx, ", "s.db.QueryRow(")
	prefix, suffix, ok := strings.Cut(source, "// A modern ledger")
	if !ok {
		t.Fatal("released scheduler history seam missing")
	}
	return []byte(prefix + verifier + "\n// A modern ledger" + suffix)
}
