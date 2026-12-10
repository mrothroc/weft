package adhoclease_test

import (
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0RuntimePreparationSourceScope(t *testing.T) {
	for _, overlap := range []bool{false, true} {
		name := "disjoint"
		if overlap {
			name = "authority-overlap"
		}
		t.Run(name, func(t *testing.T) {
			f := newUnopenedFixture(t, true)
			if overlap {
				// The authority attachment is part of the migration source footprint.
				// Resolve is pure; refusing its overlap must not create the directory.
				layout, err := runtimepath.Resolve(f.config.IssuerDirectory, "")
				if err != nil {
					t.Fatal(err)
				}
				f.config.Layout = layout
			}
			delegatedMaintenanceFence(t, f.config.Path)
			before := delegateMetadata(t, f)
			store, err := adhoclease.Open(t.Context(), f.config)
			if store != nil {
				if e := store.Close(); e != nil {
					t.Error(e)
				}
			}
			if err == nil {
				t.Fatal("fenced source opened")
			}
			if !overlap {
				var refusal *sqliteguard.MaintenanceError
				if !errors.As(err, &refusal) || refusal.SessionID != "delegate-session" {
					t.Fatal("wrong fence refusal", err)
				}
			}
			if after := delegateMetadata(t, f); after != before {
				t.Fatal("refused preparation changed source rows")
			}
			if _, e := os.Lstat(f.config.IssuerDirectory); !errors.Is(e, os.ErrNotExist) {
				t.Fatalf("refused preparation created protected authority attachment: %v (operation: %v)", e, err)
			}
		})
	}
}
