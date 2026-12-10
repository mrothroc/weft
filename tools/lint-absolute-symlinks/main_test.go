package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// gitFixture creates a temp git index holding files and symlinks and stages
// them, so trackedFiles (git ls-files -s) sees exactly those entries. Tests
// never write into the checked-out repository.
func gitFixture(t *testing.T, files, links map[string]string) string {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for rel, target := range links {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, root, "add", "-A")
	return root
}

func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...) //nolint:gosec // fixed argv in tests
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestIsMachineLocalAbsolute pins the target classification: absolute POSIX
// paths, home-relative targets and Windows absolute paths are machine-local;
// relative targets are portable and allowed.
func TestIsMachineLocalAbsolute(t *testing.T) {
	cases := []struct {
		target string
		want   bool
	}{
		{"/Users/dev/project/link-target", true},
		{"/home/dev/project/link-target", true},
		{"~/.claude/weft-hooks/link-target", true},
		{"~/hooks/link-target", true},
		{`C:\Users\dev\hooks\link-target`, true},
		{`C:/Users/dev/hooks/link-target`, true},
		{`\\server\share\hooks\link-target`, true},
		{"target.sh", false},
		{"../sibling/target.sh", false},
		{"subdir/target.sh", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isMachineLocalAbsolute(tc.target); got != tc.want {
			t.Errorf("isMachineLocalAbsolute(%q) = %v, want %v", tc.target, got, tc.want)
		}
	}
}

// TestRootFromArgs pins that a positional fixture root is honored. Without this
// the selftest would silently scan the checked-out repository instead of its
// throwaway fixture, so the guard would read as firing while never examining the
// offender.
func TestRootFromArgs(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, "."},
		{[]string{}, "."},
		{[]string{""}, "."},
		{[]string{"/tmp/fixture"}, "/tmp/fixture"},
		{[]string{"/tmp/fixture", "ignored"}, "/tmp/fixture"},
	}
	for _, tc := range cases {
		if got := rootFromArgs(tc.args); got != tc.want {
			t.Errorf("rootFromArgs(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// TestScan is the table of tracked-tree shapes the guard must classify. Each
// case stages the files in a throwaway repository so git, not the test, decides
// what is tracked.
func TestScan(t *testing.T) {
	cases := []struct {
		name           string
		files          map[string]string
		links          map[string]string
		wantViolations []string
		wantTracked    int
		wantSymlinks   int
	}{
		{
			name:           "absolute target refused",
			links:          map[string]string{"hooks/stop.sh": "/Users/dev/project/link-target"},
			wantViolations: []string{"hooks/stop.sh"},
			wantTracked:    1,
			wantSymlinks:   1,
		},
		{
			name:           "home-relative target refused",
			links:          map[string]string{"hooks/stop.sh": "~/.claude/weft-hooks/link-target"},
			wantViolations: []string{"hooks/stop.sh"},
			wantTracked:    1,
			wantSymlinks:   1,
		},
		{
			name:           "windows absolute target refused",
			links:          map[string]string{"hooks/stop.sh": `C:\Users\dev\hooks\link-target`},
			wantViolations: []string{"hooks/stop.sh"},
			wantTracked:    1,
			wantSymlinks:   1,
		},
		{
			name:         "relative symlink allowed",
			files:        map[string]string{"hooks/stop.sh": "target body\n"},
			links:        map[string]string{"hooks/alias.sh": "stop.sh"},
			wantTracked:  2,
			wantSymlinks: 1,
		},
		{
			name:         "no symlinks allowed",
			files:        map[string]string{"a.txt": "a\n", "b/c.txt": "c\n"},
			wantTracked:  2,
			wantSymlinks: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := gitFixture(t, tc.files, tc.links)
			violations, tracked, symlinks, err := scan(root)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if tracked != tc.wantTracked {
				t.Errorf("tracked = %d, want %d", tracked, tc.wantTracked)
			}
			if symlinks != tc.wantSymlinks {
				t.Errorf("symlinks = %d, want %d", symlinks, tc.wantSymlinks)
			}
			if len(violations) != len(tc.wantViolations) {
				t.Fatalf("violations = %+v, want paths %v", violations, tc.wantViolations)
			}
			for i, want := range tc.wantViolations {
				if violations[i].path != want {
					t.Errorf("violation[%d].path = %q, want %q", i, violations[i].path, want)
				}
				if violations[i].target == "" {
					t.Errorf("violation[%d] did not record the offending target", i)
				}
			}
		})
	}
}

// TestRunExitCodes pins the exit-code contract: 1 = a finding naming the
// offender, 0 = clean, 2 = could not evaluate (an empty enumeration, which a
// wrong root or a broken environment produces).
func TestRunExitCodes(t *testing.T) {
	t.Run("finding", func(t *testing.T) {
		root := gitFixture(t, nil, map[string]string{"hooks/stop.sh": "/Users/dev/project/link-target"})
		if got := run(root, os.Stdout, os.Stderr); got != 1 {
			t.Errorf("run(offending fixture) = %d, want 1", got)
		}
	})
	t.Run("clean", func(t *testing.T) {
		root := gitFixture(t, map[string]string{"a.txt": "a\n"}, nil)
		if got := run(root, os.Stdout, os.Stderr); got != 0 {
			t.Errorf("run(clean fixture) = %d, want 0", got)
		}
	})
	t.Run("vacuous", func(t *testing.T) {
		root := t.TempDir()
		runGit(t, root, "init", "-q")
		if got := run(root, os.Stdout, os.Stderr); got != 2 {
			t.Errorf("run(empty fixture) = %d, want 2", got)
		}
	})
	t.Run("operational", func(t *testing.T) {
		if got := run(filepath.Join(t.TempDir(), "does-not-exist"), os.Stdout, os.Stderr); got != 2 {
			t.Errorf("run(missing root) = %d, want 2", got)
		}
	})
}
