package quest

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func structuralKindFixture(t *testing.T, statements string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "candidate.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(statements); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestQuestOwnKindStructuralOlderSubset(t *testing.T) {
	for _, variant := range []string{"meta-only", "historical-quests-ddl"} {
		t.Run(variant, func(t *testing.T) {
			statements := `CREATE TABLE _quest_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);`
			if variant == "historical-quests-ddl" {
				// Keep compatible columns but an older CHECK definition and no later tables.
				statements = strings.Split(schema, "CREATE TABLE IF NOT EXISTS strands")[0]
				statements = strings.Replace(statements, "CHECK(status IN ("+quoteSQLStrings(QuestStatuses())+"))", "", 1)
			}
			statements += `INSERT INTO _quest_meta VALUES('schema_version','1');`
			path := structuralKindFixture(t, statements)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			err = QuestDestinationKind(path, file)
			closeErr := file.Close()
			if err != nil {
				t.Fatal("older subset own-kind refused", err)
			}
			if closeErr != nil {
				t.Fatal(closeErr)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("own-kind inspection changed older store", err)
			}
			store, err := NewStore(path)
			if err != nil {
				t.Fatal("older subset initializer refused", err)
			}
			defer func() {
				if e := store.Close(); e != nil {
					t.Error(e)
				}
			}()
			var version string
			if err = store.db.QueryRow(`SELECT value FROM _quest_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != strconv.Itoa(SchemaVersion) {
				t.Fatal("older subset did not upgrade", version, err)
			}
			var missing int
			for _, definition := range questDefinitions {
				var count int
				if err = store.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, definition[1]).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 1 {
					missing++
				}
			}
			if missing != 0 {
				t.Fatal("initializer left missing native tables", missing)
			}
		})
	}
}

func TestQuestOwnKindStructuralRefusalsPreserveBytes(t *testing.T) {
	meta := `CREATE TABLE _quest_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);`
	for _, fixture := range []struct{ name, ddl string }{
		{"zero-version", meta + `INSERT INTO _quest_meta VALUES('schema_version','0');`},
		{"negative-version", meta + `INSERT INTO _quest_meta VALUES('schema_version','-1');`},
		{"future", meta + fmt.Sprintf(`INSERT INTO _quest_meta VALUES('schema_version','%d');`, SchemaVersion+1)},
		{"mixed", meta + `INSERT INTO _quest_meta VALUES('schema_version','1');CREATE TABLE foreign_records(id TEXT);`},
		{"daemon-shape", `CREATE TABLE decision_inbox(id TEXT PRIMARY KEY,question TEXT);`},
		{"provider-shape", `CREATE TABLE tasks(id TEXT PRIMARY KEY,status TEXT);`},
		{"missing-version", meta},
		{"non-integer-version", meta + `INSERT INTO _quest_meta VALUES('schema_version','invalid');`},
		{"fractional-version", meta + `INSERT INTO _quest_meta VALUES('schema_version','1.5');`},
		{"missing-meta", `CREATE TABLE quests(id TEXT);`},
		{"empty-existing", ""},
		{"non-sqlite", ""},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var path string
			if fixture.ddl != "" {
				path = structuralKindFixture(t, fixture.ddl)
			} else {
				path = filepath.Join(t.TempDir(), "candidate.sqlite")
				var data []byte
				if fixture.name == "non-sqlite" {
					data = []byte("not a database")
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			err = QuestDestinationKind(path, file)
			closeErr := file.Close()
			if closeErr != nil {
				t.Fatal(closeErr)
			}
			if err == nil {
				t.Fatal("structural own-kind admitted foreign or invalid store")
			}
			after, e := os.ReadFile(path)
			if e != nil || !bytes.Equal(before, after) {
				t.Fatal("own-kind refusal changed bytes", e)
			}
			store, err := NewStore(path)
			if store != nil {
				_ = store.Close()
			}
			if err == nil {
				t.Fatal("initializer admitted foreign or invalid store")
			}
			after, e = os.ReadFile(path)
			if e != nil || !bytes.Equal(before, after) {
				t.Fatal("initializer refusal changed bytes", e)
			}
		})
	}
}
