package storeinit

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestAdhocReferenceFrozenHistoricalDDLUpgradeAndReopen(t *testing.T) {
	for _, historical := range []string{"schema_v59.sql", "schema_v61.sql"} {
		t.Run(historical, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "sdlc.db")
			prior, err := os.ReadFile(filepath.Join("../storage/sqlite/testdata", historical))
			if err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(string(prior)); err != nil {
				t.Fatal(err)
			}
			stamp := timefmt.Format(time.Now().UTC())
			if _, err = db.Exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('upgrade-project','Upgrade',?,?)`, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES('upgrade-task','upgrade-project','Upgrade',?,?)`, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			archive := []byte(`{"version":1,"archived_evidence":"retained verbatim"}`)
			if historical == "schema_v61.sql" {
				if _, err = db.Exec(`INSERT INTO adhoc_task_receipts(operation_id,binding_id,task_id,run_id,attempt,lease_generation,kind,request_digest,receipt,committed_at) VALUES('archived-operation','archived-binding','upgrade-task','archived-run',1,'1','progress','archived-digest',?,?)`, archive, stamp); err != nil {
					t.Fatal(err)
				}
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			issuer := conformancetest.NewAdhocIssuer(t)
			var original daemonproto.AdhocEffectScope
			var request daemonproto.AdhocEffectParams
			var cancellation daemonproto.AdhocCancelParams
			for round := 0; round < 2; round++ {
				s, err := OpenSQLite(path, root, false)
				if err != nil {
					t.Fatal(err)
				}
				err = s.WithTx(t.Context(), func(tx storage.Store) error {
					id, e := sqlite.AdhocStoreID(t.Context(), tx)
					if e != nil {
						return e
					}
					scope, e := sqlite.AdhocTaskScope(t.Context(), tx, daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: id, ProviderPartition: "partition", SourceRoot: root}, "upgrade-task")
					if e != nil {
						return e
					}
					if round == 1 {
						if scope != original {
							t.Fatal("reopen reminted the existing task lifetime")
						}
						receipt, e := sqlite.ReadAdhocEffectReceipt(t.Context(), tx, request)
						if e != nil {
							return e
						}
						if !receipt.Historical {
							t.Fatal("reopen lost immutable effect receipt")
						}
						cancelled, e := sqlite.ReadAdhocCancellation(t.Context(), tx, cancellation)
						if e != nil {
							return e
						}
						if !cancelled.Historical || cancelled.Receipt.Outcome != "cancelled" {
							t.Fatal("reopen lost cancellation tombstone")
						}
						return nil
					}
					original = scope
					if scope.TaskLifetime == "" || scope.TaskGeneration != "1" {
						t.Fatal("historical task was not backfilled")
					}
					request = issuer.Sign(t, issuer.Operation(scope, "reserve", "upgraded-reserve"))
					verified, e := daemonproto.AuthenticateAdhocEffectReference(request, daemonproto.AdhocEffectTrust{Scope: scope, Keys: issuer.Keys(scope.Audience)})
					if e != nil {
						return e
					}
					if e = verified.FirstUseAt(issuer.Now, 0); e != nil {
						return e
					}
					if e = sqlite.RecordAdhocIssuerKey(t.Context(), tx, request.Reference.Claims.KeyID, issuer.Keys(scope.Audience)[request.Reference.Claims.KeyID]); e != nil {
						return e
					}
					if e = sqlite.ReserveAdhocReferenceGuard(t.Context(), tx, request); e != nil {
						return e
					}
					receipt, e := daemonproto.NewAdhocEffectReceipt(request, "reserved", "")
					if e != nil {
						return e
					}
					if e = sqlite.PutAdhocEffectReceipt(t.Context(), tx, request, receipt, issuer.Now); e != nil {
						return e
					}
					cancellation = issuer.Cancel(t, issuer.Sign(t, issuer.Operation(scope, "progress", "upgraded-cancellation")))
					_, e = sqlite.PutAdhocCancellation(t.Context(), tx, cancellation, issuer.Now)
					return e
				})
				if err != nil {
					if closeErr := s.Close(); closeErr != nil {
						t.Error(closeErr)
					}
					t.Fatal(err)
				}
				if historical == "schema_v61.sql" {
					var retained []byte
					if err = s.(*sqlite.SQLiteStore).DB().QueryRow(`SELECT receipt FROM adhoc_task_receipts WHERE operation_id='archived-operation'`).Scan(&retained); err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(retained, archive) {
						t.Fatal("upgrade changed archival receipt bytes")
					}
				}
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestAdhocReferenceCurrentReopenRefusesLostLedger(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	s, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.(*sqlite.SQLiteStore).DB().Exec(`DROP TABLE adhoc_effect_consumptions`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLite(path, root, false)
	if s != nil {
		_ = s.Close()
	}
	if err == nil {
		t.Fatal("current store reopened with lost replay ledger")
	}
}
