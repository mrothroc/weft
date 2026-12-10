//go:build darwin || linux

package unifieddispatch

import (
	"database/sql"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func openDaemonDB(t *testing.T, f *fixture) *sql.DB {
	t.Helper()
	return e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(f.pub.Env.Root, ".weft", "daemon.db"))
}
