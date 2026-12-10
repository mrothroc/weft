package sqliteuri

import (
	"path/filepath"
	"testing"
)

func TestFile(t *testing.T) {
	const query = "mode=rw&_pragma=foreign_keys(1)&literal=%2F+value"
	for _, tc := range []struct{ name, path, want string }{
		{"drive", "C:/workspace/.weft/daemon.db", "file:///C:/workspace/.weft/daemon.db"},
		{"posix", "/workspace/.weft/daemon.db", "file:///workspace/.weft/daemon.db"},
		{"escaped", "/workspace/a #?%/.weft/daemon.db", "file:///workspace/a%20%23%3F%25/.weft/daemon.db"},
		{"unc", "//server/share/.weft/daemon.db", "file:////server/share/.weft/daemon.db"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := File(filepath.FromSlash(tc.path), query), tc.want+"?"+query; got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}
