//go:build darwin || linux

package adhoclease_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/sqliteguard"
)

type witnessExporter interface {
	ExportMaintenanceWitness(context.Context) (public.MaintenancePayload, error)
}
type preparedObservation interface {
	WithPreparedObservation(context.Context, sqliteguard.Plan, public.MaintenanceRequest, func(context.Context) error) error
}

// This fixture authorizes read-only preparation, never Begin or a business effect.
func witnessPreparedScope(t *testing.T, f *fixture, accept func(context.Context) error) error {
	t.Helper()
	_, err := f.db.Exec(`CREATE TABLE IF NOT EXISTS witness_control(singleton INTEGER PRIMARY KEY,phase TEXT,epoch INTEGER,plan BLOB,permit_active INTEGER,migration_id TEXT,source_fingerprint TEXT,mapping_digest TEXT,provider_namespace TEXT,repo_root TEXT);
 INSERT OR IGNORE INTO witness_control VALUES(1,'legacy',0,'{}',0,'','','','','')`)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(f.config.Path)
	raw := []byte(`{}`)
	digest := public.MaintenanceBytesDigest(raw)
	plan := sqliteguard.Plan{ID: "observation", RepoRoot: root}
	request := public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native", StoreID: "store", Root: root}, Plan: public.MaintenancePlanRef{PlanID: plan.ID, ManifestDigest: digest, Digest: digest}, SessionID: "inspection", Epoch: "0", PrincipalID: "operator"}, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Payload: public.MaintenancePayload{Format: "native-maintenance-m0-plan-v2", Digest: digest, Data: raw}, Prepare: true, Limit: 1}
	unsupported := func() error {
		return public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", public.MethodMaintenanceSessionBegin, "", "inspection")
	}
	config := sqliteguard.Config{Control: "witness_control", Receipts: "witness_receipts", SourcePath: f.config.Path,
		Verify: func(ctx context.Context, c *sql.Conn, _ sqliteguard.Plan) error {
			var phase string
			return c.QueryRowContext(ctx, "SELECT phase FROM witness_control").Scan(&phase)
		},
		CurrentSources: func(context.Context, *sql.Conn, sqliteguard.Plan) ([]public.MaintenanceSource, error) {
			return nil, unsupported()
		},
		Stage: func(context.Context, *sql.Conn, sqliteguard.State, public.MaintenanceRequest) error {
			return unsupported()
		},
		Operate: func(context.Context, *sql.Conn, sqliteguard.State, string, public.MaintenanceRequest, []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
			return public.MaintenanceResult{}, unsupported()
		},
		Preflight: func(method string, p public.MaintenanceRequest) error {
			if method != public.MethodMaintenanceSessionState || !p.Prepare {
				return unsupported()
			}
			return nil
		},
	}
	owner := sqliteguard.NewOwner(f.db, config)
	port, ok := any(owner).(preparedObservation)
	if !ok {
		t.Fatal("prepared observation scope port missing")
	}
	return port.WithPreparedObservation(t.Context(), plan, request, accept)
}
func witnessPayload(t *testing.T, ctx context.Context, cfg adhoclease.Config) (public.MaintenancePayload, error) {
	t.Helper()
	var payload public.MaintenancePayload
	err := adhoclease.WithMaintenanceQuiescence(ctx, cfg, func(v adhoclease.MaintenanceQuiescence) error {
		port, ok := any(v).(witnessExporter)
		if !ok {
			t.Fatal("witness export port missing")
		}
		var err error
		payload, err = port.ExportMaintenanceWitness(ctx)
		return err
	})
	return payload, err
}
func TestM0WitnessExportReadOnly(t *testing.T) {
	f := newFixture(t)
	err := witnessPreparedScope(t, f, func(ctx context.Context) error {
		var exported public.MaintenancePayload
		err := adhoclease.ObserveMaintenanceForTest(ctx, f.config, func(v adhoclease.MaintenanceQuiescence) error {
			port, ok := any(v).(witnessExporter)
			if !ok {
				t.Fatal("witness export port missing")
			}
			var e error
			exported, e = port.ExportMaintenanceWitness(ctx)
			return e
		}, func(db *sql.DB) {
			for _, query := range []string{`INSERT INTO _dispatch_admission_meta(key,value) VALUES('write-probe','value')`, `UPDATE _dispatch_admission_meta SET value=value WHERE key='authority_id'`, `DELETE FROM _dispatch_admission_meta WHERE key='write-probe'`, `CREATE TABLE write_probe(id INTEGER)`} {
				func() {
					tx, e := db.Begin()
					if e != nil {
						t.Fatal(e)
					}
					defer func() { _ = tx.Rollback() }()
					_, e = tx.Exec(query)
					if e == nil || !strings.Contains(strings.ToLower(e.Error()), "readonly") {
						t.Fatalf("witness export admitted a write: %v", e)
					}
				}()
			}
		}, nil, nil)
		if err == nil && len(exported.Data) == 0 {
			t.Fatal("empty witness export positive control")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(`UPDATE _dispatch_admission_meta SET value=value WHERE key='authority_id'`); err != nil {
		t.Fatal("ordinary unfenced writer refused", err)
	}
}
func TestM0WitnessExportRejectsNonM0Caller(t *testing.T) {
	f := newFixture(t)
	var retained witnessExporter
	err := adhoclease.WithMaintenanceQuiescence(t.Context(), f.config, func(v adhoclease.MaintenanceQuiescence) error {
		port, ok := any(v).(witnessExporter)
		if !ok {
			t.Fatal("witness export port missing")
		}
		_, e := port.ExportMaintenanceWitness(t.Context())
		var refusal *adhoclease.MaintenanceQuiescenceError
		if !errors.As(e, &refusal) || refusal.Reason != "exclusion_unavailable" {
			t.Fatalf("non-M0 witness export reached storage: %v", e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = witnessPreparedScope(t, f, func(ctx context.Context) error {
		err := adhoclease.WithMaintenanceQuiescence(ctx, f.config, func(v adhoclease.MaintenanceQuiescence) error {
			port, ok := any(v).(witnessExporter)
			if !ok {
				t.Fatal("witness export port missing")
			}
			retained = port
			_, e := port.ExportMaintenanceWitness(ctx)
			if e != nil {
				return e
			}
			_, e = port.ExportMaintenanceWitness(context.Background())
			if e == nil {
				t.Fatal("non-M0 witness export reached storage")
			}
			return nil
		})
		if err != nil {
			return err
		}
		called := false
		if err = m0inventory.WithWitnessExport(ctx, f.config, "", func(digest string, payload public.MaintenancePayload) error {
			called = true
			if !public.ValidLifecycleDigest(digest) || len(payload.Data) == 0 {
				t.Fatal("native adapter lost witness projection")
			}
			return nil
		}); err != nil {
			return err
		}
		if !called {
			t.Fatal("native adapter did not call witness continuation")
		}
		if err = m0inventory.WithWitnessExport(ctx, f.config, public.MaintenanceBytesDigest([]byte("foreign")), func(string, public.MaintenancePayload) error { t.Fatal("foreign witness digest accepted"); return nil }); err == nil {
			t.Fatal("foreign witness digest accepted")
		}
		if _, err = retained.ExportMaintenanceWitness(ctx); err == nil {
			t.Fatal("expired witness export scope survived")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = retained.ExportMaintenanceWitness(t.Context()); err == nil {
		t.Fatal("expired witness export scope survived")
	}
}
func TestM0WitnessExportContainsNoKeyMaterial(t *testing.T) {
	f := newFixture(t)
	if _, err := adhoclease.EnrollIssuer(t.Context(), f.config, false); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(f.config.IssuerDirectory, "*.key"))
	if err != nil || len(paths) == 0 {
		t.Fatal("missing fixture key", err)
	}
	key, err := os.ReadFile(paths[0])
	if err != nil || len(key) != ed25519.PrivateKeySize {
		t.Fatal("invalid fixture key", err)
	}
	before := quiescenceAuthorityFiles(t, f.config.IssuerDirectory)
	err = witnessPreparedScope(t, f, func(ctx context.Context) error {
		payload, e := witnessPayload(t, ctx, f.config)
		if e != nil {
			return e
		}
		rows, e := maintenance.DecodeSourceRows(payload)
		if e != nil {
			return e
		}
		if len(rows.Records) < 2 {
			t.Fatal("witness/provenance projection empty")
		}
		layers := append([][]byte{payload.Data}, rows.Records...)
		for _, secret := range [][]byte{key, key[:ed25519.SeedSize], key[ed25519.SeedSize:]} {
			for _, encoded := range [][]byte{secret, []byte(base64.StdEncoding.EncodeToString(secret)), []byte(hex.EncodeToString(secret))} {
				for _, layer := range layers {
					if bytes.Contains(layer, encoded) {
						t.Fatal("key material escaped witness export")
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	after := quiescenceAuthorityFiles(t, f.config.IssuerDirectory)
	if len(after) != len(before) {
		t.Fatal("witness export changed authority files")
	}
	for name, metadata := range before {
		if after[name] != metadata {
			t.Fatal("witness export changed authority file", name)
		}
	}
}
