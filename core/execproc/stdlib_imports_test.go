package execproc

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestReviewExecprocImportsStdlibOnly checks execproc and its shared text helper
// over every shipped file, including files for other GOOS targets.
func TestReviewExecprocImportsStdlibOnly(t *testing.T) {
	scanned, imports := 0, 0
	for _, dir := range []string{".", "../internal/boundedtext"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := filepath.Join(dir, entry.Name())
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			scanned++
			for _, spec := range file.Imports {
				imports++
				path := strings.Trim(spec.Path.Value, `"`)
				if dir == "." && path == "wefthq.dev/weft/core/internal/boundedtext" {
					continue // The helper itself is also scanned.
				}
				first := path
				if i := strings.Index(path, "/"); i >= 0 {
					first = path[:i]
				}
				if strings.Contains(first, ".") {
					t.Errorf("%s imports non-standard-library package %s", name, path)
				}
			}
		}
	}
	// Positive control: an empty scan must not pass.
	if scanned == 0 || imports == 0 {
		t.Fatalf("scan saw %d files and %d imports", scanned, imports)
	}
}

// launchNonceShape is the RFC 4122 version 4 form persisted launch evidence has
// always used.
var launchNonceShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// TestReviewLaunchNonceFormat guards persistence compatibility: the nonce is
// stored as adhoc_execution_drains.execution_id TEXT and was a uuid v4 string.
func TestReviewLaunchNonceFormat(t *testing.T) {
	seen := make(map[string]bool, 64)
	for i := 0; i < 64; i++ {
		nonce, err := newLaunchNonce()
		if err != nil {
			t.Fatal(err)
		}
		if !launchNonceShape.MatchString(nonce) {
			t.Fatalf("nonce %q is not an RFC 4122 v4 identifier", nonce)
		}
		if seen[nonce] {
			t.Fatalf("duplicate nonce %q", nonce)
		}
		seen[nonce] = true
	}
}
