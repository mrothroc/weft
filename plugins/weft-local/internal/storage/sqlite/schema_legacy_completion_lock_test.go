package sqlite

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLegacyCompletionLocksReportedAtMigrationOnly(t *testing.T) {
	for _, version := range []int{54, 55} {
		for _, locks := range []int{0, 2, 11} {
			t.Run(strconv.Itoa(version)+"/"+strconv.Itoa(locks), func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "legacy ' database.db")
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				ddl := strings.Replace(schema, taskWSJFDefinitions+",\n", "", 1)
				if version == 54 {
					raw, readErr := os.ReadFile("testdata/schema_v54.sql")
					if readErr != nil {
						t.Fatal(readErr)
					}
					ddl = string(raw)
				}
				if _, err := db.Exec(ddl); err != nil {
					t.Fatal(err)
				}
				if version == 55 {
					removeAttestationCutoverForHistoricalFixture(t, db)
					if _, err := db.Exec(`INSERT INTO _weft_meta(key,value) VALUES('schema_version','55')`); err != nil {
						t.Fatal(err)
					}
				}
				for i := 0; i < locks; i++ {
					seedSentinelRow(t, db, "tasks", tableSentinelSpec{overrides: map[string]string{"id": "legacy-" + strconv.Itoa(i), "status": "todo", "priority": "medium", "locked_by": "old-holder"}})
				}
				if version == 55 {
					seedSentinelRow(t, db, "tasks", tableSentinelSpec{overrides: map[string]string{"id": "bound", "status": "todo", "priority": "medium", "locked_by": "bound-holder"}})
					if _, err := db.Exec(`INSERT INTO task_completion_locks VALUES('bound','bound-holder','bound-row',1,'')`); err != nil {
						t.Fatal(err)
					}
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				for open := 0; open < 2; open++ {
					var logs bytes.Buffer
					previous := slog.Default()
					slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
					s, err := New(path, root, false)
					slog.SetDefault(previous)
					if err != nil {
						t.Fatal(err)
					}
					var orphanHolds int
					if err := s.DB().QueryRow("SELECT count(*) FROM worker_process_holds WHERE queue_id='bound-row'").Scan(&orphanHolds); err != nil || orphanHolds != 0 {
						t.Fatal("pre-v70 orphan was converted into a hold", err)
					}
					if err := s.Close(); err != nil {
						t.Fatal(err)
					}
					found := 0
					for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
						if line == "" {
							continue
						}
						var entry map[string]any
						if err := json.Unmarshal([]byte(line), &entry); err != nil {
							t.Fatal(err)
						}
						if entry["msg"] != "legacy completion locks require operator recovery" {
							continue
						}
						found++
						t.Logf("diagnostic: %s", line)
						if locks == 0 || version == 55 || open > 0 {
							t.Fatal("plain store open emitted legacy completion-lock warning")
						}
						command, ok := entry["inspection"].(string)
						if entry["level"] != "WARN" || entry["count"] != float64(locks) || !ok || entry["phase"] != "migration" {
							t.Fatal("legacy store warning omitted count or exact inspection command")
						}
						if locks <= 10 && (!strings.Contains(command, "tasks get --task-id") || strings.Contains(command, "sqlite3")) {
							t.Fatal("migration legacy warning did not prefer weft reads")
						}
						if locks > 10 && (!strings.Contains(command, "sqlite3") || !strings.Contains(command, "task_completion_locks")) {
							t.Fatal("large legacy warning omitted bounded fallback")
						}
						// Read-only dispatchers prove both command forms select this database.
						script := "env() { export \"$1\"; shift; \"$@\"; }; sqlite3() { printf '%s\\n' \"$1\"; }; weft() { printf '%s\\n' \"$WEFT_DB\"; }; " + command
						out, err := exec.Command("/bin/sh", "-c", script).Output()
						actual, pathErr := filepath.EvalSymlinks(path)
						if err != nil || pathErr != nil || strings.TrimSpace(string(out)) != strings.TrimSpace(strings.Repeat(actual+"\n", func() int {
							if locks <= 10 {
								return locks
							}
							return 1
						}())) {
							t.Fatal("legacy inspection command changed database path")
						}
					}
					want := 0
					if locks > 0 && version == 54 && open == 0 {
						want = 1
					}
					if found != want {
						t.Fatalf("legacy migration did not report exactly one recovery warning: got %d want %d", found, want)
					}
				}
			})
		}
	}
}

func TestLegacyCompletionLockDiagnosticFailureDoesNotFailOpen(t *testing.T) {
	s := newTestStore(t)
	path, root := s.dbPath, s.projectRoot
	// The diagnostic count fails independently of schema lineage verification.
	if _, err := s.DB().Exec(`DROP TABLE task_completion_locks`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := New(path, root, false)
	if err != nil {
		t.Fatalf("legacy-lock diagnostic prevented ordinary store open: %v", err)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
}
