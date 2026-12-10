//go:build unix

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func setCLIJournalMode(t *testing.T, path, query, want string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var mode string
	if err := db.QueryRowContext(t.Context(), query).Scan(&mode); err != nil || mode != want {
		t.Fatalf("%s = %q, %v, want %q", query, mode, err, want)
	}
}

func invokeEnableWAL(t *testing.T, ctx context.Context, root string) (string, error) {
	t.Helper()
	restore := newInvocation().bind(rootCmd)
	defer restore()
	leaf, rest, err := rootCmd.Find([]string{"adhoc", "enable-wal"})
	if err != nil || len(rest) != 0 || leaf.Name() != "enable-wal" {
		t.Fatalf("enable-wal command not registered: %v", err)
	}
	cmd := newAdhocErrorTestCommand(t, leaf, leaf.RunE)
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"--root", root})
	err = cmd.Execute()
	return stdout.String(), err
}

func TestAdhocEnableWAL(t *testing.T) {
	for _, name := range []string{"convert", "already-wal", "held", "missing"} {
		t.Run(name, func(t *testing.T) {
			f := newEnrollmentFixture(t)
			if name == "missing" {
				path := filepath.Join(f.root, ".weft", "daemon.db")
				_, err := invokeEnableWAL(t, t.Context(), f.root)
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("enable-wal missing store = %v, want not found", err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("enable-wal materialized missing store: %v", err)
				}
				return
			}
			cfg := f.seed(t)
			if name == "convert" || name == "held" {
				setCLIJournalMode(t, cfg.Path, "PRAGMA main.journal_mode=DELETE", "delete")
				setCLIJournalMode(t, cfg.Path, "PRAGMA main.journal_mode", "delete")
			}
			ctx := t.Context()
			if name == "held" {
				db, err := sql.Open("sqlite", cfg.Path)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				conn, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
					t.Fatal(err)
				}
				defer func() { _, _ = conn.ExecContext(ctx, "ROLLBACK") }()
				out, err := invokeEnableWAL(t, ctx, f.root)
				var typed interface{ ErrorKind() string }
				if out != "" || !errors.As(err, &typed) || typed.ErrorKind() != "adhoc_enrollment_filesystem_busy" {
					t.Fatalf("enable-wal held store returned stdout=%q error=%v, want typed native contention", out, err)
				}
				setCLIJournalMode(t, cfg.Path, "PRAGMA main.journal_mode", "delete")
				return
			}

			before, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			out, err := invokeEnableWAL(t, ctx, f.root)
			if err != nil || strings.TrimSpace(out) != "wal" {
				t.Fatalf("enable-wal returned stdout=%q error=%v, want observed wal", out, err)
			}
			after, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			if name == "already-wal" && !bytes.Equal(before, after) {
				t.Fatal("enable-wal rewrote the already-WAL main file")
			}
			setCLIJournalMode(t, cfg.Path, "PRAGMA main.journal_mode", "wal")
			if name == "already-wal" {
				// The main file can stay byte-identical while a write commits to WAL.
				setCLIJournalMode(t, cfg.Path, "PRAGMA main.user_version", "0")
			}
			store, err := adhoclease.Open(ctx, cfg)
			if err != nil {
				t.Fatalf("writable issuer refused after enable-wal: %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAdhocEnableWALDoesNotCheckpointExistingWAL(t *testing.T) {
	f := newEnrollmentFixture(t)
	cfg := f.seed(t)
	db, err := sql.Open("sqlite", cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0; PRAGMA user_version=867"); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// Copy the main file and live WAL while the original is idle, simulating
	// an already-WAL journal left with committed frames after a process exit.
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(cfg.Path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+suffix, data, 0600); err != nil { //nolint:gosec // G703: destination is inside this test's private t.TempDir fixture.
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := invokeEnableWAL(t, t.Context(), root)
	if err != nil || strings.TrimSpace(out) != "wal" {
		t.Fatalf("enable-wal returned stdout=%q error=%v, want observed wal", out, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("enable-wal checkpointed the already-WAL main file: %v", err)
	}
}

func TestAdhocWritableCLIReportsJournalMode(t *testing.T) {
	f := newEnrollmentFixture(t)
	cfg := f.seed(t)
	setCLIJournalMode(t, cfg.Path, "PRAGMA main.journal_mode=DELETE", "delete")
	inputs := runtimepath.CaptureProcess()
	for _, entry := range []string{"enroll", "recover-binding"} {
		t.Run(entry, func(t *testing.T) {
			var err error
			switch entry {
			case "enroll":
				cmd := newAdhocErrorTestCommand(t, adhocEnrollCmd, func(c *cobra.Command, a []string) error {
					return runAdhocEnroll(c, a, inputs.Paths)
				})
				cmd.SetArgs([]string{"--root", f.root, "--rotate"})
				err = safeEnrollmentErrorAtRoot(cmd.Execute(), f.root)
			case "recover-binding":
				cmd := newAdhocErrorTestCommand(t, recoverBindingCmd, func(c *cobra.Command, a []string) error {
					return runRecoverBinding(c, a, inputs)
				})
				cmd.SetArgs([]string{"--root", f.root, "--expected-record", strings.Repeat("a", 64), "--reason", "fixture", "f8526c70-b9e9-493f-9195-69109bfd9982"})
				err = cmd.Execute()
			}
			var typed interface{ ErrorKind() string }
			if !errors.As(err, &typed) || typed.ErrorKind() != "adhoc_issuer_journal_mode" ||
				!strings.Contains(err.Error(), "delete") || !strings.Contains(err.Error(), "weft adhoc enable-wal") {
				t.Fatalf("%s lost the typed journal-mode refusal and remedy: %v", entry, err)
			}
		})
	}
}
