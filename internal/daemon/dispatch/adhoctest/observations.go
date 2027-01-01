//go:build unix

package adhoctest

import (
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func LeaseRefs(t *testing.T, root string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "-C", root, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git for-each-ref: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func AdmissionRowCount(t *testing.T, root string) int {
	t.Helper()
	path := filepath.Join(root, ".weft", "daemon.db")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 0
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	var tables int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_admissions'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables == 0 {
		return 0
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM dispatch_admissions`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}
