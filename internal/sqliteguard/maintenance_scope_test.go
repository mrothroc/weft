package sqliteguard

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMaintenanceSourceScopeFingerprint(t *testing.T) {
	db, e := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	db.SetMaxOpenConns(1)
	if _, e = db.Exec(`CREATE TABLE original(id TEXT PRIMARY KEY,body BLOB,answer TEXT);INSERT INTO original VALUES('id',x'00ff','original')`); e != nil {
		t.Fatal(e)
	}
	c, e := db.Conn(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := c.Close(); e != nil {
			t.Error(e)
		}
	}()
	first, e := FingerprintScope(t.Context(), c, []string{"original"})
	if e != nil {
		t.Fatal(e)
	}
	if first.SchemaDigest == "" || first.LogicalDigest == "" {
		t.Fatal("empty scope evidence")
	}
	if _, e = c.ExecContext(t.Context(), `UPDATE original SET answer='changed'`); e != nil {
		t.Fatal(e)
	}
	changed, e := FingerprintScope(t.Context(), c, []string{"original"})
	if e != nil {
		t.Fatal(e)
	}
	if changed.SchemaDigest != first.SchemaDigest || changed.LogicalDigest == first.LogicalDigest {
		t.Fatal("row drift not distinguished from schema", first, changed)
	}
	if _, e = c.ExecContext(t.Context(), `CREATE INDEX additional ON original(answer)`); e != nil {
		t.Fatal(e)
	}
	indexed, e := FingerprintScope(t.Context(), c, []string{"original"})
	if e != nil {
		t.Fatal(e)
	}
	if indexed.SchemaDigest == changed.SchemaDigest || indexed.LogicalDigest == changed.LogicalDigest {
		t.Fatal("schema drift not covered", changed, indexed)
	}
	if _, e = FingerprintScope(t.Context(), c, []string{"original", "original"}); e == nil {
		t.Fatal("duplicate source scope accepted")
	}
}
