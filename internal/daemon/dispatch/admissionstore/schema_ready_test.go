package admissionstore

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestSchemaReadinessRequiresEveryProducedObject(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Enumerate what the real producers created, independently of the parser.
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	rows, err := db.Query("SELECT name,type FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%' AND type IN ('table','index')")
	if err != nil {
		t.Fatal(err)
	}
	type object struct{ name, kind string }
	var objects []object
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.name, &o.kind); err != nil {
			t.Fatal(err)
		}
		objects = append(objects, o)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if len(objects) == 0 {
		t.Fatal("no producer objects")
	}
	for _, o := range objects {
		t.Run(o.name, func(t *testing.T) {
			// Roll back each removal, preserving one canonical producer fixture.
			sentinel := fmt.Errorf("rollback test removal")
			err := s.immediate(t.Context(), func(c *sql.Conn) error {
				ready, err := schemaReady(t.Context(), c)
				if err != nil || !ready {
					t.Fatalf("complete schema ready=%v: %v", ready, err)
				}
				if _, err := c.ExecContext(t.Context(), "DROP "+o.kind+" \""+o.name+"\""); err != nil {
					return err
				}
				ready, err = schemaReady(t.Context(), c)
				if err != nil || ready {
					t.Errorf("missing %s %s: ready=%v, err=%v", o.kind, o.name, ready, err)
				}
				if o.kind == "index" {
					if _, err := c.ExecContext(t.Context(), "CREATE TABLE \""+o.name+"\" (value TEXT)"); err != nil {
						return err
					}
					ready, err = schemaReady(t.Context(), c)
					if err != nil || ready {
						t.Errorf("index replaced by table: ready=%v, err=%v", ready, err)
					}
				}
				return sentinel
			})
			if !errors.Is(err, sentinel) {
				t.Fatal(err)
			}
		})
	}
}

func TestSchemaReadinessMarkers(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key, value string
		ready      bool
	}{
		{"schema_version", adhoclease.CurrentSchemaVersion, true},
		{"schema_version", adhoclease.IssuerSchemaVersion, true},
		{"schema_version", adhoclease.LegacySchemaVersion, false},
		{"schema_version", "unsupported", false},
		{"submission_schema_version", "unsupported", false},
		{"provider_schema_version", "unsupported", false},
		{"authority_id", "", false},
	} {
		t.Run(tc.key+"/"+tc.value, func(t *testing.T) {
			sentinel := fmt.Errorf("rollback marker")
			err := s.immediate(t.Context(), func(c *sql.Conn) error {
				if _, err := c.ExecContext(t.Context(), "UPDATE _dispatch_admission_meta SET value=? WHERE key=?", tc.value, tc.key); err != nil {
					return err
				}
				ready, err := schemaReady(t.Context(), c)
				if err != nil || ready != tc.ready {
					t.Errorf("ready=%v want=%v: %v", ready, tc.ready, err)
				}
				return sentinel
			})
			if !errors.Is(err, sentinel) {
				t.Fatal(err)
			}
		})
	}
}
