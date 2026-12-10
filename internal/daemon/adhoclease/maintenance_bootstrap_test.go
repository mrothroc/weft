package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

func bootstrapMaintenance(t *testing.T, path string) {
	t.Helper()
	store, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := store.Close(); e != nil {
			t.Error(e)
		}
	}()
	root := filepath.Dir(path)
	mappings := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "owner", RepoRoot: root}}
	digest, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.MigrationOwner().Begin(t.Context(), sqliteguard.Plan{ID: "bootstrap-session", SourceFingerprint: strings.Repeat("a", 64), MappingDigest: digest, ProviderNamespace: "owner", RepoRoot: root, Mappings: mappings})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdhocMaintenanceBootstrapWriters(t *testing.T) {
	for _, branch := range []string{"native", "genesis", "transition"} {
		t.Run(branch, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "daemon.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if e := db.Close(); e != nil {
					t.Error(e)
				}
			}()
			if _, err = db.Exec(`CREATE TABLE effects(id TEXT PRIMARY KEY)`); err != nil {
				t.Fatal(err)
			}
			effect := func(c *sql.Conn) error {
				_, e := c.ExecContext(t.Context(), `INSERT INTO effects VALUES('effect')`)
				return e
			}
			var apply func() error
			switch branch {
			case "native":
				s := &Store{db: db}
				apply = func() error { return s.write(t.Context(), effect) }
			case "genesis":
				nonce, e := randomReference()
				if e != nil {
					t.Fatal(e)
				}
				apply = func() error {
					_, e := openContinuity(t.Context(), db, filepath.Join(root, "issuer"), "issuer", path, &continuityEnrollment{Anchor: nonce, Kind: "genesis", Commit: effect})
					return e
				}
			case "transition":
				w, e := OpenContinuity(t.Context(), db, filepath.Join(root, "issuer"), "issuer", path)
				if e != nil {
					t.Fatal(e)
				}
				apply = func() error { return w.Write(t.Context(), "authority_transition", effect) }
			}
			// The same real callback succeeds without maintenance, not a fake port.
			if err = apply(); err != nil {
				t.Fatal("unfenced positive", err)
			}
			if _, err = db.Exec(`DELETE FROM effects`); err != nil {
				t.Fatal(err)
			}
			if branch == "genesis" {
				nonce, e := randomReference()
				if e != nil {
					t.Fatal(e)
				}
				// Start a second genuine genesis so its callback must execute again.
				apply = func() error {
					_, e := openContinuity(t.Context(), db, filepath.Join(root, "second-issuer"), "issuer", path, &continuityEnrollment{Anchor: nonce, Kind: "genesis", Commit: effect})
					return e
				}
				if _, err = db.Exec(`DROP TABLE adhoc_continuity`); err != nil {
					t.Fatal(err)
				}
			}
			bootstrapMaintenance(t, path)
			err = apply()
			var blocked *sqliteguard.MaintenanceError
			if !errors.As(err, &blocked) || !strings.Contains(err.Error(), "bootstrap-session") {
				t.Fatalf("native writer escaped maintenance: %v", err)
			}
			var count int
			if e := db.QueryRowContext(context.Background(), `SELECT count(*) FROM effects`).Scan(&count); e != nil || count != 0 {
				t.Fatalf("effect committed: %d %v", count, e)
			}
		})
	}
}
