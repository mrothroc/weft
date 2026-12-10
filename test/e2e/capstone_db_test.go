package e2e

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestOpenCapstoneDBWaitsForWALLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	// The lock holder uses the shared writer opener too; its busy timeout does
	// not change the exclusive lock it takes below.
	writer, err := e2eutil.OpenCapstoneWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	// A normal WAL write transaction permits readers. Exclusive locking mode
	// takes a reader-blocking lock and retains it until this connection closes.
	if _, err := writer.Exec("PRAGMA locking_mode=EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := writer.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("expected WAL journal, got %q err=%v", mode, err)
	}
	for _, query := range []string{
		"CREATE TABLE escalations (id INTEGER PRIMARY KEY)",
		"BEGIN IMMEDIATE",
		"INSERT INTO escalations (id) VALUES (1)",
	} {
		if _, err := writer.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	released := make(chan error, 1)
	go func() {
		time.Sleep(500 * time.Millisecond)
		_, commitErr := writer.Exec("COMMIT")
		closeErr := writer.Close()
		if commitErr != nil {
			released <- commitErr
			return
		}
		released <- closeErr
	}()
	t.Cleanup(func() {
		if err := <-released; err != nil {
			t.Errorf("release WAL lock: %v", err)
		}
	})

	reader := e2eutil.OpenCapstoneDB(t, path)
	var count int
	if err := reader.QueryRow("SELECT COUNT(*) FROM escalations").Scan(&count); err != nil {
		t.Fatalf("read while WAL writer holds lock: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 committed escalation, got %d", count)
	}
}

func TestWaitCapstoneEscalationCount(t *testing.T) {
	for _, name := range []string{"delayed_row", "delayed_schema", "absent_file"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			// The reader goes first, through the read-only opener, while the file
			// does not exist yet: it must not create it, and an absent file must
			// read as "no escalation yet" rather than as a failure. The writer
			// below creates the schema and the row, as the plugin does.
			reader := e2eutil.OpenCapstoneDBReadOnly(t, path)
			// absent_file: nothing creates daemon.db until the reader has already
			// failed to open it, so the wait's absent-file path is exercised.
			var writer *sql.DB
			if name != "absent_file" {
				writer = e2eutil.OpenCapstoneDB(t, path)
			}
			const schema = "CREATE TABLE escalations (task_id TEXT)"
			if name == "delayed_row" {
				if _, err := writer.Exec(schema); err != nil {
					t.Fatal(err)
				}
			}
			observed := make(chan struct{})
			stop := make(chan struct{})
			done := make(chan error, 1)
			const delay = 200 * time.Millisecond
			// The writer starts delay after the reader's first observation and
			// may itself wait up to CapstoneBusyTimeout for the polling reader's
			// lock before it commits. The margin covers scheduling of the writer
			// goroutine and the reader's next poll under a loaded gate host.
			const schedulingMargin = 2 * time.Second
			waitBound := delay + e2eutil.CapstoneBusyTimeout + schedulingMargin
			go func() {
				select {
				case <-observed:
				case <-stop:
					done <- nil
					return
				}
				timer := time.NewTimer(delay)
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-stop:
					done <- nil
					return
				}
				if name == "absent_file" {
					// Use the same busy-timeout writer contract as every other
					// delayed writer: an opener without a busy handler would make
					// the INSERT fail with SQLITE_BUSY whenever the polling reader
					// holds the store's lock under load.
					w, err := e2eutil.OpenCapstoneWriter(path)
					if err != nil {
						done <- err
						return
					}
					defer func() { _ = w.Close() }()
					writer = w
				}
				if name == "delayed_schema" || name == "absent_file" {
					if _, err := writer.Exec(schema); err != nil {
						done <- err
						return
					}
				}
				_, err := writer.Exec("INSERT INTO escalations (task_id) VALUES (?)", "target")
				done <- err
			}()
			t.Cleanup(func() {
				close(stop)
				if err := <-done; err != nil {
					t.Errorf("delayed escalation writer: %v", err)
				}
			})
			var firstObservation time.Time
			sawAbsentFile := false
			count, err := e2eutil.WaitCapstoneEscalationCountObserved(reader, "target", 1, waitBound, func(count int, err error) {
				if err != nil && strings.Contains(err.Error(), "unable to open database file") {
					sawAbsentFile = true
				}
				if firstObservation.IsZero() && (err != nil || count == 0) {
					firstObservation = time.Now()
					close(observed)
				}
			})
			if err != nil || count != 1 {
				t.Fatalf("expected 1 committed escalation after waiting, got %d err=%v", count, err)
			}
			if firstObservation.IsZero() || time.Since(firstObservation) < delay {
				t.Fatalf("wait did not engage for at least %s; first observation=%v", delay, firstObservation)
			}
			if name == "absent_file" && !sawAbsentFile {
				t.Fatal("the wait never observed the absent store; the absent-file path was not exercised")
			}
			t.Logf("escalation_rows=%d wait_elapsed=%s saw_absent_file=%t", count, time.Since(firstObservation), sawAbsentFile)
		})
	}
	// contended_writer_waits is the deterministic reproduction for the delayed
	// escalation writer: a reader holds an open read transaction across the
	// writer's INSERT. Without a busy timeout the writer returns SQLITE_BUSY
	// immediately (red); with one it waits for the lock and commits after the
	// reader releases it (green).
	t.Run("contended_writer_waits", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "daemon.db")
		setup := e2eutil.OpenCapstoneDB(t, path)
		if _, err := setup.Exec("CREATE TABLE escalations (task_id TEXT)"); err != nil {
			t.Fatal(err)
		}

		reader := e2eutil.OpenCapstoneDBReadOnly(t, path)
		tx, err := reader.Begin()
		if err != nil {
			t.Fatal(err)
		}
		var held int
		if err := tx.QueryRow("SELECT count(*) FROM escalations").Scan(&held); err != nil {
			_ = tx.Rollback()
			t.Fatalf("reader acquiring its lock: %v", err)
		}

		writer, err := e2eutil.OpenCapstoneWriter(path)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = writer.Close() })

		started := make(chan struct{})
		writerDone := make(chan error, 1)
		go func() {
			close(started)
			_, err := writer.Exec("INSERT INTO escalations (task_id) VALUES (?)", "target")
			writerDone <- err
		}()
		<-started
		select {
		case err := <-writerDone:
			_ = tx.Rollback()
			t.Fatalf("writer did not wait for the reader's lock: %v", err)
		case <-time.After(150 * time.Millisecond):
		}
		if err := tx.Rollback(); err != nil {
			t.Fatalf("releasing the reader's lock: %v", err)
		}
		select {
		case err := <-writerDone:
			if err != nil {
				t.Fatalf("writer did not commit after the reader released: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("writer did not commit after the reader released")
		}
		var count int
		if err := reader.QueryRow("SELECT count(*) FROM escalations WHERE task_id=?", "target").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("expected 1 committed escalation, got %d", count)
		}
	})

	for _, tc := range []struct {
		name, setup, reason string
	}{
		{"missing_schema_timeout", "", "timed out"},
		{"missing_row_timeout", "CREATE TABLE escalations (task_id TEXT)", "timed out"},
		{"unrelated_row_timeout", "CREATE TABLE escalations (task_id TEXT); INSERT INTO escalations VALUES ('other')", "timed out"},
		{"duplicates", "CREATE TABLE escalations (task_id TEXT); INSERT INTO escalations VALUES ('target'), ('target')", "unexpected count"},
		{"unexpected_sql_error", "CREATE TABLE escalations (wrong_column TEXT)", "query failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := e2eutil.OpenCapstoneDB(t, filepath.Join(t.TempDir(), "daemon.db"))
			if tc.setup != "" {
				if _, err := db.Exec(tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			observations := 0
			_, err := e2eutil.WaitCapstoneEscalationCountObserved(db, "target", 1, 100*time.Millisecond, func(int, error) { observations++ })
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected %s, got %v", tc.reason, err)
			}
			for _, field := range []string{"task_id=", "expected=1", "last_count=", "count_valid=", "last_error=", "elapsed=", "timeout="} {
				if !strings.Contains(err.Error(), field) {
					t.Errorf("missing diagnostic %s: %v", field, err)
				}
			}
			if tc.reason != "timed out" && observations != 1 {
				t.Fatalf("unexpected result should fail on first observation, got %d", observations)
			}
		})
	}
}
