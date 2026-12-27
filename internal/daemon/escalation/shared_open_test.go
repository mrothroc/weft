package escalation_test

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/daemon/runstate"
)

func TestSharedOpenRefusesLegacyBeforeInitialization(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	if err = os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE escalations(id TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for name, open := range map[string]func() error{
		"pool": func() error {
			s, e := poolstore.Open(ctx, root, nil)
			if s != nil {
				_ = s.Close()
			}
			return e
		},
		"admission": func() error { return admissionstore.New(path).Initialize(ctx) },
		"runstate":  func() error { return runstate.New(path).Initialize(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			var legacy *escalation.LegacyEscalationSchemaError
			if err := open(); !errors.As(err, &legacy) {
				t.Fatalf("expected legacy refusal, got %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("daemon.db changed", err)
			}
		})
	}
}
