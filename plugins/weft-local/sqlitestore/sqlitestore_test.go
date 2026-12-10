package sqlitestore_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
	"wefthq.dev/weft/plugins/weft-local/servicetest"
	"wefthq.dev/weft/plugins/weft-local/sqlitestore"
)

var fixtureOpeners = []struct {
	name   string
	create func(string, string, bool) (*sqlitestore.SQLiteStore, error)
	open   func(string, string, bool) (*sqlitestore.SQLiteStore, error)
}{
	{
		name: "sqlitestore",
		create: func(path, root string, exportEnabled bool) (*sqlitestore.SQLiteStore, error) {
			return sqlitestore.NewForWrite(context.Background(), path, root, exportEnabled)
		},
		open: sqlitestore.New,
	},
	{"servicetest", servicetest.NewSQLiteStore, servicetest.NewSQLiteStore},
}

const ledgerTable = "_weft_plugin_weft_local_migrations"

func TestFixtureStoreOpen(t *testing.T) {
	for _, opener := range fixtureOpeners {
		t.Run(opener.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "store.db")
			store, err := opener.create(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if store != nil {
					closeStore(t, store)
				}
			})
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}

			var version int
			if err := store.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != sqlite.SchemaVersion {
				t.Fatalf("schema version = %d, want %d (error: %v)", version, sqlite.SchemaVersion, err)
			}

			project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "Fixture project"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.GetProject(t.Context(), project.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != project.Name {
				t.Fatalf("project name = %q, want %q", got.Name, project.Name)
			}

			assertCohabitationLedger(t, store)

			if _, err := store.DB().Exec("DELETE FROM "+ledgerTable+" WHERE name=?", migrations.Steps[0].Name); err != nil {
				t.Fatal(err)
			}
			closeStore(t, store)
			store = nil

			reopened, err := opener.open(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeStore(t, reopened) })
			assertCohabitationLedger(t, reopened)
			got, err = reopened.GetProject(t.Context(), project.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != project.Name {
				t.Fatalf("reopened project name = %q, want %q", got.Name, project.Name)
			}
		})

		t.Run(opener.name+"/invalid_path", func(t *testing.T) {
			root := t.TempDir()
			store, err := opener.open(root, root, false)
			if store != nil {
				closeStore(t, store)
			}
			if store != nil || err == nil {
				t.Fatalf("opening a directory returned store=%v, error=%v", store, err)
			}
		})
	}
}

func TestFixtureStoreRefusesMalformedLedger(t *testing.T) {
	for _, opener := range fixtureOpeners {
		t.Run(opener.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "store.db")
			fixture, err := sqlite.New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			_, err = fixture.DB().Exec("CREATE TABLE " + ledgerTable + " (broken TEXT)")
			closeStore(t, fixture)
			if err != nil {
				t.Fatal(err)
			}

			store, err := opener.open(path, root, false)
			if store != nil {
				closeStore(t, store)
			}
			if store != nil || err == nil || !strings.Contains(err.Error(), "plugin cohabitation migrations:") {
				t.Fatalf("opening a malformed ledger returned store=%v, error=%v", store, err)
			}
		})
	}
}

func assertCohabitationLedger(t *testing.T, store *sqlitestore.SQLiteStore) {
	t.Helper()
	names, err := migrations.AppliedStepNames(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range migrations.Steps {
		if !slices.Contains(names, step.Name) {
			t.Errorf("ledger %v is missing step %q", names, step.Name)
		}
	}
}

func closeStore(t *testing.T, store *sqlitestore.SQLiteStore) {
	t.Helper()
	if err := store.Close(); err != nil {
		t.Errorf("close SQLite store: %v", err)
	}
}
