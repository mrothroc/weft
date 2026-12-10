//go:build unix

package cliartifact

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testTamperedGoBinding(t *testing.T) {
	cases := []struct{ name, reason string }{
		{"go_sha", "captured real Go digest changed"},
		{"go_path", "captured real Go digest changed"},
		{"owner_sha", "Go binding identity mismatch"},
		{"directory_mode", "Go binding directory is not private"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newShimProbeFixture(t)
			binding := goOwnerBinding{Schema: 1, GoPath: f.realGo, GoSHA: f.goSHA, OwnerSHA: f.ownerSHA}
			root, err := os.OpenRoot(f.directory)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			switch tc.name {
			case "go_sha":
				binding.GoSHA = strings.Repeat("0", 64)
			case "go_path":
				// A different regular executable, with the required basename,
				// must be rejected before even its first env probe. Echo is also
				// harmless if the digest-check mutation reaches it.
				raw, err := os.ReadFile("/bin/echo")
				if err != nil {
					t.Fatal(err)
				}
				directory := t.TempDir()
				other, err := os.OpenRoot(directory)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = other.Close() }()
				if err := other.WriteFile("go", raw, 0700); err != nil {
					t.Fatal(err)
				}
				binding.GoPath = filepath.Join(directory, "go")
			case "owner_sha":
				binding.OwnerSHA = strings.Repeat("0", 64)
			case "directory_mode":
				if err := root.Chmod(".", 0755); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := root.Chmod(".", 0700); err != nil {
						t.Error(err)
					}
				}()
			}
			raw, err := json.Marshal(binding)
			if err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(goBindingFile, raw, 0600); err != nil {
				t.Fatal(err)
			}
			out, err, expired := runBoundedShim(t, f.shim, f.env())
			if expired || err == nil || !strings.Contains(out, "unsupported_test_build_configuration: ") || !strings.Contains(out, tc.reason) {
				t.Errorf("tampered binding did not refuse at its guard: deadline=%v err=%v output=%s", expired, err, out)
			} else {
				t.Logf("WATCHED refusal [%s]: %s", tc.name, strings.TrimSpace(out))
			}
			// Recovery observes depth before any probe/exec; zero proves that
			// tampering never reached that boundary, even for the fake Go path.
			if depth := f.depth(t); depth != 0 {
				t.Errorf("tampered binding reached execution boundary: depth=%d", depth)
			}
		})
	}
}
