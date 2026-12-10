package adhoclease_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

func delegatedMaintenanceFence(t *testing.T, path string) {
	t.Helper()
	owner, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	}()
	root := filepath.Dir(path)
	maps := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "owner", RepoRoot: root}}
	digest, err := sqliteguard.MappingDigest(maps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = owner.MigrationOwner().Begin(t.Context(), sqliteguard.Plan{ID: "delegate-session", SourceFingerprint: strings.Repeat("a", 64), MappingDigest: digest, ProviderNamespace: "owner", RepoRoot: root, Mappings: maps}); err != nil {
		t.Fatal(err)
	}
}

func delegateMetadata(t *testing.T, f *fixture) string {
	t.Helper()
	rows, err := f.db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND (name='_dispatch_admission_meta' OR substr(name,1,6)='adhoc_') ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	tables := []string{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	scope, err := sqliteguard.FingerprintScope(t.Context(), f.db, tables)
	if err != nil {
		t.Fatal(err)
	}
	return scope.LogicalDigest
}

func TestAdhocMaintenanceDelegatedPublicWriters(t *testing.T) {
	for _, branch := range []string{"open-original", "open-current", "enroll-original", "rotate-enrolled"} {
		t.Run(branch, func(t *testing.T) {
			for _, fenced := range []bool{false, true} {
				name := "unfenced"
				if fenced {
					name = "fenced"
				}
				t.Run(name, func(t *testing.T) {
					f := newUnopenedFixture(t, strings.HasSuffix(branch, "original"))
					if branch == "rotate-enrolled" {
						if _, err := adhoclease.EnrollIssuer(t.Context(), f.config, false); err != nil {
							t.Fatal(err)
						}
					}
					before := delegateMetadata(t, f)
					if fenced {
						delegatedMaintenanceFence(t, f.config.Path)
					}
					var err error
					if strings.HasPrefix(branch, "open-") {
						f.store, err = adhoclease.Open(t.Context(), f.config)
					} else {
						_, err = adhoclease.EnrollIssuer(t.Context(), f.config, branch == "rotate-enrolled")
					}
					if fenced {
						var refusal *sqliteguard.MaintenanceError
						if !errors.As(err, &refusal) || refusal.SessionID != "delegate-session" {
							t.Fatal("delegated public writer escaped its native fence", err)
						}
						if after := delegateMetadata(t, f); after != before {
							t.Fatal("refused delegated writer changed admission metadata")
						}
					} else {
						if err != nil {
							t.Fatal("genuine delegated effect control", err)
						}
						if after := delegateMetadata(t, f); after == before {
							t.Fatal("positive control did not reach a real metadata effect")
						}
					}
				})
			}
		})
	}
}

func TestAdhocMaintenanceEnrolledObservationRemainsReadOnly(t *testing.T) {
	f := newUnopenedFixture(t)
	original, err := adhoclease.EnrollIssuer(t.Context(), f.config, false)
	if err != nil {
		t.Fatal(err)
	}
	before := delegateMetadata(t, f)
	delegatedMaintenanceFence(t, f.config.Path)
	observed, err := adhoclease.EnrollIssuer(t.Context(), f.config, false)
	if err != nil {
		t.Fatal("existing enrollment observation is not a writer", err)
	}
	if observed != original {
		t.Fatal("read-only enrollment identity changed", observed, original)
	}
	if after := delegateMetadata(t, f); before != after {
		t.Fatal("historical enrollment read changed metadata")
	}
}
