package adhoclease

import (
	"path/filepath"
	"testing"
)

func TestAuthorityConnectionURI(t *testing.T) {
	for _, tc := range []struct{ name, path, want string }{
		{"drive", "C:/workspace/.weft/daemon.db", "file:///C:/workspace/.weft/daemon.db"},
		{"posix", "/workspace/.weft/daemon.db", "file:///workspace/.weft/daemon.db"},
		{"escaped", "/workspace/a #?%/.weft/daemon.db", "file:///workspace/a%20%23%3F%25/.weft/daemon.db"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, renewal := range []bool{false, true} {
				query := "mode=rw&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
				if renewal {
					query = "mode=rw&_pragma=foreign_keys(1)"
				}
				if got, want := connectionURI(filepath.FromSlash(tc.path), renewal), tc.want+"?"+query; got != want {
					t.Errorf("renewal=%v: got %q, want %q", renewal, got, want)
				}
			}
		})
	}
}
