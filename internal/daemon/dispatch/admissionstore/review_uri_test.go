package admissionstore

import (
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// TestReviewSQLiteURIWindowsDrivePath pins the SQLite file URI shape for a
// Windows drive path, a path needing escaping, and a UNC-style path.
func TestReviewSQLiteURIWindowsDrivePath(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"C:/Users/op/proj/.weft/daemon.db", "file:///C:/Users/op/proj/.weft/daemon.db?mode=rw"},
		{"/Users/op/my proj#1/.weft/daemon.db", "file:///Users/op/my%20proj%231/.weft/daemon.db?mode=rw"},
	}
	for _, tc := range cases {
		if got := sqliteuri.File(tc.path, "mode=rw"); got != tc.want {
			t.Errorf("sqliteuri.File(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
	// A UNC-style slash path must not become the URI authority.
	if got := sqliteuri.File("//server/share/.weft/daemon.db", "mode=rw"); !strings.HasPrefix(got, "file:///") {
		t.Errorf("UNC-style path produced a non-empty authority: %q", got)
	}
}
