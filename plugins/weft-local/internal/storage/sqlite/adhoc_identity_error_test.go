package sqlite

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestFreshSchemaAdhocIdentityFailureHasContext(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	_, err = db.Exec(`CREATE TABLE _weft_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL); CREATE TRIGGER refuse_identity BEFORE INSERT ON _weft_meta WHEN NEW.key='adhoc_store_id' BEGIN SELECT RAISE(ABORT,'fixture identity failure'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	s := &SQLiteStore{db: db}
	err = s.createFreshSchema(t.Context())
	if err == nil || !strings.Contains(err.Error(), "recording ad hoc store identity") || !strings.Contains(err.Error(), "fixture identity failure") {
		t.Fatalf("identity failure lacks init context: %v", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("identity failure lost underlying error")
	}
}
