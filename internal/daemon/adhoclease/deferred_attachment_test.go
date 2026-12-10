package adhoclease_test

import (
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAdhocReferenceDeferredAttachmentChecksContinuity(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-first-attachment", true: "after-attachment"}[cached], func(t *testing.T) {
			f := newFixture(t)
			var old []byte
			if err := f.db.QueryRow(`SELECT head FROM adhoc_continuity WHERE id=1`).Scan(&old); err != nil {
				t.Fatal(err)
			}
			grant := f.grant(t)
			if cached {
				if _, err := f.store.ReferenceBootstrapForKey(t.Context(), "provider", ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.db.Exec(`UPDATE adhoc_continuity SET head=? WHERE id=1`, old); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.ReferenceBootstrapForKey(t.Context(), "provider", ""); err == nil {
				t.Fatal("deferred attachment exported keys from restored journal")
			}
			if err := f.store.Fence(t.Context(), grant); err == nil {
				t.Fatal("cached context allowed rollback retirement")
			}
		})
	}
}

func TestAdhocReferenceProvenanceMigrationRequiresEvidence(t *testing.T) {
	for _, mode := range []string{"matching", "partial", "stale", "copy", "missing-key", "missing-witness", "corrupt-witness"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			var old []byte
			if err := f.db.QueryRow(`SELECT head FROM adhoc_continuity WHERE id=1`).Scan(&old); err != nil {
				t.Fatal(err)
			}
			f.grant(t)
			if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			statement := `DELETE FROM _dispatch_admission_meta WHERE key IN ('attachment_format','attachment_provenance')`
			if mode == "partial" {
				statement = `DELETE FROM _dispatch_admission_meta WHERE key='attachment_format'`
			}
			if _, err := f.db.Exec(statement); err != nil {
				t.Fatal(err)
			}
			if mode == "stale" {
				if _, err := f.db.Exec(`UPDATE adhoc_continuity SET head=? WHERE id=1`, old); err != nil {
					t.Fatal(err)
				}
			}

			if mode == "copy" {
				copied := filepath.Join(t.TempDir(), "daemon.db")
				if _, err := f.db.Exec(`VACUUM INTO ?`, copied); err != nil {
					t.Fatal(err)
				}
				f.config.Path = copied
			}
			if mode == "missing-key" {
				entries, err := os.ReadDir(f.config.IssuerDirectory)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if filepath.Ext(entry.Name()) == ".key" {
						if err := os.Remove(filepath.Join(f.config.IssuerDirectory, entry.Name())); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if mode == "missing-witness" {
				if err := os.Remove(filepath.Join(f.config.IssuerDirectory, "witness.json")); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "corrupt-witness" {
				if err := os.WriteFile(filepath.Join(f.config.IssuerDirectory, "witness.json"), []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			reopened, err := adhoclease.Open(t.Context(), f.config)
			if reopened != nil {
				f.store = reopened
			}
			if (err == nil) != (mode == "matching") {
				t.Fatalf("provenance migration %s: %v", mode, err)
			}
			if mode == "matching" {
				if _, err = f.db.Exec(`DELETE FROM _dispatch_admission_meta WHERE key='attachment_provenance'`); err != nil {
					t.Fatal(err)
				}
				if _, err = f.store.ReferenceBootstrapForKey(t.Context(), "provider", ""); err == nil {
					t.Fatal("cached authority ignored changed provenance")
				}
			}
		})
	}
}
