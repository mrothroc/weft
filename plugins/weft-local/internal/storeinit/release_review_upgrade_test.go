package storeinit_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// Historical stores must upgrade through the same opener used by the lazy plugin store.
func TestOpenSQLite_PreV56ReleaseReviewUpgrade(t *testing.T) {
	for _, version := range []int{54, 55} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			root := t.TempDir()
			var err error
			root, err = filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", root, "-c", "commit.gpgsign=false"}, args...)...)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			git("init", "-b", "main")
			git("config", "user.name", "Fixture")
			git("config", "user.email", "fixture@example.invalid")
			content := []byte("committed review fixture\n")
			if err := os.WriteFile(filepath.Join(root, "review.txt"), content, 0600); err != nil {
				t.Fatal(err)
			}
			git("add", "review.txt")
			git("commit", "-m", "fixture")

			path := filepath.Join(t.TempDir(), "historical.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			raw, err := os.ReadFile("../storage/sqlite/testdata/schema_v54.sql")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(string(raw)); err != nil {
				t.Fatal(err)
			}
			if version == 55 {
				// This fixture delta is copied from the historical completion-lock migration.
				delta, err := os.ReadFile("../storage/sqlite/testdata/schema_v54_to_v55.sql")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(string(delta)); err != nil {
					t.Fatal(err)
				}
			}
			var beforeVersion int
			if err := db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&beforeVersion); err != nil || beforeVersion != version {
				t.Fatalf("historical version: %d/%v", beforeVersion, err)
			}
			const stamp = "2026-01-01T00:00:00.000000000Z"
			for _, seed := range []struct {
				query string
				args  []any
			}{
				{`INSERT INTO projects (id,name,created_at,updated_at) VALUES ('project','Project',?,?)`, []any{stamp, stamp}},
				{`INSERT INTO releases (id,project_id,name,status,labels,created_at,updated_at) VALUES ('release','project','Release','in_progress',?,?,?)`, []any{"repo:" + filepath.Base(root), stamp, stamp}},
				{`INSERT INTO tasks (id,project_id,release_id,title,created_at,updated_at) VALUES ('task','project','release','Task',?,?)`, []any{stamp, stamp}},
				{`INSERT INTO review_results (rowid,id,task_id,release_id,review_type,verdict,findings_json,source_sha,reviewed_at,created_at)
 VALUES (7,'old-design','task','release','design','needs_revision','[{"historical":true}]','old-design-source',?,?),
 (73,'old-code','task','release','code','approved','[]','old-code-source',?,?)`, []any{stamp, stamp, stamp, stamp}},
			} {
				if _, err := db.Exec(seed.query, seed.args...); err != nil {
					t.Fatal(err)
				}
			}
			columns := upgradeColumnNames(t, db, "review_results")
			if len(columns) != 9 {
				t.Fatalf("historical review shape: %v", columns)
			}
			before := upgradeReviewSnapshot(t, db, columns)

			// Compare actual complete schemas, including tables appended to fresh-store DDL.
			fresh, err := sqlite.New(filepath.Join(t.TempDir(), "fresh.db"), root, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := fresh.Close(); err != nil {
					t.Error(err)
				}
			})
			logUpgradeSchemaDifferences(t, db, fresh.DB())
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			store, err := storeinit.OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			backups, err := filepath.Glob(fmt.Sprintf("%s.pre-migration-v%d-*.backup", path, version))
			if err != nil || len(backups) != 1 {
				t.Fatalf("historical rebuild backups = %v, %v", backups, err)
			}
			copyDB, err := sql.Open("sqlite", "file:"+backups[0]+"?mode=ro&immutable=1")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = copyDB.Close() })
			if got := upgradeColumnNames(t, copyDB, "review_results"); !reflect.DeepEqual(got, columns) {
				t.Fatalf("backup schema = %v, original = %v", got, columns)
			}
			if got := upgradeReviewSnapshot(t, copyDB, columns); !reflect.DeepEqual(got, before) {
				t.Fatalf("backup values = %v, original = %v", got, before)
			}

			upgraded := store.(*sqlite.SQLiteStore)
			var afterVersion int
			if err := upgraded.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&afterVersion); err != nil || afterVersion != sqlite.SchemaVersion {
				t.Fatalf("production upgrade version: %d/%v", afterVersion, err)
			}
			currentColumns := upgradeColumnNames(t, upgraded.DB(), "review_results")
			if len(currentColumns) != 10 || currentColumns[len(currentColumns)-1] != "evidence_json" {
				t.Fatalf("upgraded evidence column absent: %v", currentColumns)
			}
			if got := upgradeReviewSnapshot(t, upgraded.DB(), columns); !reflect.DeepEqual(got, before) {
				t.Fatalf("historical values or rowids changed: got=%v want=%v", got, before)
			}
			var emptyEvidence int
			if err := upgraded.DB().QueryRow("SELECT count(*) FROM review_results WHERE evidence_json=''").Scan(&emptyEvidence); err != nil || emptyEvidence != 2 {
				t.Fatalf("legacy evidence default: %d/%v", emptyEvidence, err)
			}

			ctx := context.Background()
			head, err := releasecode.Head(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			e := releasecode.Evidence{Version: releasecode.Version1, Provider: releasecode.Provider{ID: "weft-local", Source: "bundled", Evaluator: "static", EvaluatorVersion: "1", PolicyVersion: "1"}, ProjectID: "project", ReleaseID: "release", Declared: []string{"review.txt"}, Guidance: "complete historical upgrade fixture"}
			svc := service.NewReleaseCodeReviewService(store)
			marker, err := svc.BeginReleaseCodeReview(ctx, e)
			if err != nil {
				t.Fatal(err)
			}
			e, err = releasecode.Decode(marker.EvidenceJSON)
			if err != nil {
				t.Fatal(err)
			}
			e.Complete = true
			e.Root = root
			e.Commit = head
			e.Files = []releasecode.File{{Path: "review.txt", Bytes: int64(len(content)), SHA256: releasecode.Hash(content), ApplicableChecks: 1, CompletedChecks: 1}}
			e.Reason = "complete fixture evaluation"
			terminal, err := svc.CompleteReleaseCodeReview(ctx, e, model.ReviewVerdictApproved, "[]", releasecode.Hash(content))
			if err != nil {
				t.Fatal(err)
			}
			latest, err := store.GetLatestReviewResult(ctx, "release", model.ReviewTypeCode)
			if err != nil || latest == nil || !reflect.DeepEqual(latest, terminal) || latest.TaskID != "" || latest.Verdict != model.ReviewVerdictApproved {
				t.Fatalf("service publication/readback: %+v/%v", latest, err)
			}
			saved, err := releasecode.Decode(latest.EvidenceJSON)
			if err != nil {
				t.Fatal(err)
			}
			if err := saved.Validate("project", "release"); err != nil {
				t.Fatal(err)
			}
			if saved.Commit != head || !reflect.DeepEqual(saved.Files, e.Files) {
				t.Fatalf("published commit/roster changed: %+v", saved)
			}
			if got := upgradeReviewSnapshot(t, upgraded.DB(), columns); !reflect.DeepEqual(got, before) {
				t.Fatalf("publication changed historical rows: got=%v want=%v", got, before)
			}
			t.Logf("production opener upgraded v%d to v%d; preserved rowids 7/73 and all historical fields; Begin/Complete latest approved row %s", version, afterVersion, latest.ID)
		})
	}
}

func upgradeColumnNames(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%q)", table))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var columns []string
	for rows.Next() {
		var cid, required, pk int
		var name, dataType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &dataType, &required, &defaultValue, &pk); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

func upgradeReviewSnapshot(t *testing.T, db *sql.DB, columns []string) [][]any {
	t.Helper()
	quoted := make([]string, len(columns))
	for i, col := range columns {
		quoted[i] = `"` + strings.ReplaceAll(col, `"`, `""`) + `"`
	}
	rows, err := db.Query("SELECT rowid," + strings.Join(quoted, ",") + " FROM review_results WHERE id IN ('old-design','old-code') ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var result [][]any
	for rows.Next() {
		values := make([]any, len(columns)+1)
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func logUpgradeSchemaDifferences(t *testing.T, old, current *sql.DB) {
	t.Helper()
	tables := func(db *sql.DB) map[string]bool {
		rows, err := db.Query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := rows.Close(); err != nil {
				t.Error(err)
			}
		}()
		result := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			result[name] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return result
	}
	previous := tables(old)
	now := tables(current)
	for table := range previous {
		if !now[table] {
			t.Logf("historical-only table: %s", table)
			continue
		}
		a := upgradeColumnNames(t, old, table)
		b := upgradeColumnNames(t, current, table)
		if !reflect.DeepEqual(a, b) {
			t.Logf("changed columns %s: historical=%v current=%v", table, a, b)
		}
	}
	for table := range now {
		if !previous[table] {
			t.Logf("current-only table: %s", table)
		}
	}
}
