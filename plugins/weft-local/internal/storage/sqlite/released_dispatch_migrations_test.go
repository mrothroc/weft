package sqlite

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// Snapshots are main's released files at 9e8ec2329, not this branch's rebuild
// declarations. Restamped modern ledgers belong in the schema-ensure path.
func TestReleasedDispatchMigrationsUnchanged(t *testing.T) {
	for _, name := range []string{"schema_migrations_v61_v62.go", "schema_migrations_v62_v63.go"} {
		want, err := os.ReadFile("testdata/released_" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("released migration %s differs from main's immutable snapshot", name)
		}
	}
}

// Read the actual released declaration from the frozen Git snapshot, never the
// scheduler rebuild's declaration under test.
func releasedDispatchV62DDL(t *testing.T) string {
	t.Helper()
	literals := releasedDispatchConstants(t, "testdata/released_schema_migrations_v61_v62.go.txt")
	if literals["dispatchLifecycleTablesDDL"] == "" || literals["dispatchTaskDeleteTriggerDDL"] == "" {
		t.Fatal("released v62 snapshot incomplete")
	}
	return literals["dispatchLifecycleTablesDDL"] + literals["dispatchTaskDeleteTriggerDDL"]
}

func releasedDispatchV63DDL(t *testing.T) string {
	t.Helper()
	v62 := releasedDispatchConstants(t, "testdata/released_schema_migrations_v61_v62.go.txt")
	v63 := releasedDispatchConstants(t, "testdata/released_schema_migrations_v62_v63.go.txt")
	if v63["dispatchExecutionTablesDDL"] == "" {
		t.Fatal("released v63 snapshot incomplete")
	}
	reservations, _, _ := strings.Cut(v62["dispatchLifecycleTablesDDL"], "CREATE TABLE dispatch_lifecycle_handles")
	trigger := strings.Replace(v62["dispatchTaskDeleteTriggerDDL"], "h.owns_task=1", "(h.owns_task=1 OR (h.authority_kind='task_execution' AND h.holder_kind<>'none'))", 1)
	return reservations + v63["dispatchExecutionTablesDDL"] + trigger
}

func releasedDispatchConstants(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	literals := map[string]string{}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			v := spec.(*ast.ValueSpec)
			if len(v.Names) == 1 && len(v.Values) == 1 {
				if lit, ok := v.Values[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					value, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					literals[v.Names[0].Name] = value
				}
			}
		}
	}
	return literals
}

func TestReleasedDispatchHistoricalUpgrades(t *testing.T) {
	for _, version := range []int{22, 23, 30, 33, 57, 61, 62, 63} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			before := map[string]map[string]string{}
			columns := map[string][]columnTuple{}
			if version >= 62 {
				// Produce representative session, handle and immutable receipt bytes,
				// then project only columns that existed in the released v62 ledger.
				request := reservationParams(t, s, task.ID)
				reserved, err := s.ReserveDispatchSession(t.Context(), request)
				if err != nil {
					t.Fatal(err)
				}
				p := daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: daemonproto.DispatchLifecycleBinding{AuthorityID: "released-authority", Scope: "released-scope", AdmissionKey: "released-operation", ProviderAdmissionKey: "released-key", RunID: "released-run", InputDigest: strings.Repeat("a", 64), TaskID: task.ID, SessionID: reserved.SessionID, PreparationID: reserved.PreparationID, RepoRoot: s.projectRoot}, Generation: "1", ClaimID: "released-claim", OwnershipToken: reserved.OwnershipToken, ExpectedProviderNamespace: reserved.ProviderNamespace}
				opened, err := s.OpenDispatchLifecycle(t.Context(), p)
				if err != nil {
					t.Fatal(err)
				}
				for _, kind := range []string{"seal_rejected", "abandon"} {
					if _, err := s.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, opened.Handle, kind), nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			legacyColumns := map[string]string{
				"dispatch_session_reservations": "preparation_id,request_digest,request,provider_namespace,task_id,repo_root,session_id,ownership_token,state,run_id,abandon_effect_id,created_at,updated_at",
				"dispatch_lifecycle_handles":    "authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at",
				"dispatch_lifecycle_receipts":   "authority_id,authority_scope,operation_key,run_id,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at",
			}

			if version == 63 {
				legacyColumns["dispatch_lifecycle_handles"] = "authority_kind,authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at,acquisition_id,expires_at,session_id,holder_kind,claimant,claimed_at"
				legacyColumns["dispatch_lifecycle_receipts"] = "authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at"
			}
			if version >= 62 {
				for table, cols := range legacyColumns {
					if _, err := s.db.Exec("CREATE TEMP TABLE saved_" + table + " AS SELECT " + cols + " FROM " + table); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, statement := range []string{"DROP TRIGGER dispatch_task_delete_guard", "DROP TABLE dispatch_lifecycle_receipts", "DROP TABLE dispatch_lifecycle_handles", "DROP TABLE dispatch_session_reservations"} {
				if _, err := s.db.Exec(statement); err != nil {
					t.Fatal(err)
				}
			}
			if version >= 62 {
				ddl := releasedDispatchV62DDL(t)
				if version == 63 {
					ddl = releasedDispatchV63DDL(t)
				}
				if _, err := s.db.Exec(ddl); err != nil {
					t.Fatal(err)
				}
				for table, cols := range legacyColumns {
					if _, err := s.db.Exec("INSERT INTO " + table + "(" + cols + ") SELECT " + cols + " FROM saved_" + table); err != nil {
						t.Fatal(err)
					}
					columns[table] = pragmaTableColumns(t, s.db, table)
					before[table] = selectColumnValues(t, s.db, table, columns[table])
				}
			}
			if version < 58 {
				removeAttestationCutoverForHistoricalFixture(t, s.db)
			}
			if _, err := s.db.Exec("UPDATE _weft_meta SET value=? WHERE key='schema_version'", strconv.Itoa(version)); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			upgraded, err := New(s.dbPath, s.projectRoot, false)
			if err != nil {
				t.Fatalf("genuine v%d ledger upgrade: %v", version, err)
			}
			defer func() {
				if err := upgraded.Close(); err != nil {
					t.Error(err)
				}
			}()
			for table, cols := range columns {
				assertEveryColumnPreserved(t, "released ledger upgrade", upgraded.db, table, cols, before[table])
			}
			if _, err := upgraded.GetTask(t.Context(), task.ID); err != nil {
				t.Fatalf("upgrade lost existing task: %v", err)
			}
			tx, err := upgraded.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyDispatchSchema(tx, schedulerCancelTablesDDL, dispatchExecutionDeleteTriggerDDL); err != nil {
				if rollbackErr := tx.Rollback(); rollbackErr != nil {
					t.Error(rollbackErr)
				}
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
