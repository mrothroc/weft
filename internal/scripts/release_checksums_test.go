package scripts

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReleaseChecksums(t *testing.T) {
	script, err := filepath.Abs("release-checksums")
	if err != nil {
		t.Fatal(err)
	}
	const manifest = "checksums.txt"

	t.Run("six platforms", func(t *testing.T) {
		dist := t.TempDir()
		for _, osName := range []string{"linux", "darwin", "windows"} {
			for _, arch := range []string{"amd64", "arm64"} {
				for _, prefix := range []string{"weft-", "weft-local-"} {
					name := prefix + "vX-" + osName + "-" + arch
					if osName == "windows" {
						name += ".exe"
					}
					if err := os.WriteFile(filepath.Join(dist, name), []byte(name), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		if err := os.Mkdir(filepath.Join(dist, "weft-directory"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("weft-vX-linux-amd64", filepath.Join(dist, "weft-link")); err != nil {
			t.Fatal(err)
		}

		if out, err := exec.Command(script, dist).CombinedOutput(); err != nil {
			t.Fatalf("generate checksums: %v\n%s", err, out)
		}
		data, err := os.ReadFile(filepath.Join(dist, manifest))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if len(lines) != 12 {
			t.Fatalf("checksums.txt has %d lines, want 12", len(lines))
		}

		// Names come from the manifest under test, so they are resolved through
		// a root confined to the dist directory rather than joined onto it.
		distRoot, err := os.OpenRoot(dist)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := distRoot.Close(); err != nil {
				t.Error(err)
			}
		})

		var names []string
		seen := make(map[string]bool)
		for _, line := range lines {
			_, name, ok := strings.Cut(line, "  ")
			if !ok || name == "" {
				t.Fatalf("invalid checksum line %q", line)
			}
			if name == manifest {
				t.Fatalf("%s lists itself", manifest)
			}
			if seen[name] {
				t.Fatalf("duplicate checksum for %q", name)
			}
			seen[name] = true
			names = append(names, name)
			if !filepath.IsLocal(name) || filepath.Base(name) != name {
				t.Fatalf("checksum listed %q, want a bare file name in the dist directory", name)
			}
			info, err := distRoot.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Mode().IsRegular() {
				t.Fatalf("checksum listed a non-regular file %q", name)
			}
		}
		if !slices.IsSorted(names) {
			t.Fatalf("checksum filenames are out of order: %v", names)
		}

		cmd := exec.Command("sha256sum", "-c", manifest)
		if _, err := exec.LookPath("sha256sum"); err != nil {
			cmd = exec.Command("shasum", "-a", "256", "-c", manifest)
		}
		cmd.Dir = dist
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("verify checksums: %v\n%s", err, out)
		}
		t.Log("verified 12 sorted, unique checksums")
	})

	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		{name: "empty directory", code: 1, want: "no matching regular files"},
		{name: "missing argument", code: 2, want: "usage:"},
		{name: "unreadable directory", code: 2, want: "cannot read directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dist := t.TempDir()
			var args []string
			switch tc.name {
			case "empty directory":
				args = []string{dist}
			case "unreadable directory":
				if os.Geteuid() == 0 {
					t.Skip("root can read directories without read permission")
				}
				if err := os.Chmod(dist, 0o111); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(dist, 0o700); err != nil {
						t.Error(err)
					}
				})
				args = []string{dist}
			}
			cmd := exec.Command(script, args...)
			cmd.Dir = dist
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != tc.code || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("want exit %d and stderr containing %q, got %v\n%s", tc.code, tc.want, err, &stderr)
			}
			t.Logf("exit %d: %s", exit.ExitCode(), strings.TrimSpace(stderr.String()))
			if _, err := os.Stat(filepath.Join(dist, manifest)); !os.IsNotExist(err) {
				t.Fatalf("expected no %s after refusal, stat returned %v", manifest, err)
			}
		})
	}
}
