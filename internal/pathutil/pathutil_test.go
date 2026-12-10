package pathutil

import (
	"os"
	"path/filepath"
	"testing"
)

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", p, err)
	}
	return abs
}

func TestWithinBasicContainment(t *testing.T) {
	root := mustAbs(t, "/tmp/foo")
	cases := []struct {
		candidate string
		want      bool
	}{
		{mustAbs(t, "/tmp/foo"), true},         // equal
		{mustAbs(t, "/tmp/foo/a/b.go"), true},  // nested
		{mustAbs(t, "/tmp/foobar"), false},     // sibling prefix collision
		{mustAbs(t, "/tmp/foobar/baz"), false}, // sibling prefix collision, nested
		{mustAbs(t, "/tmp"), false},            // parent
		{mustAbs(t, "/etc/passwd"), false},     // unrelated
	}
	for _, tc := range cases {
		if got := Within(root, tc.candidate); got != tc.want {
			t.Errorf("Within(%q, %q) = %v, want %v", root, tc.candidate, got, tc.want)
		}
	}
}

func TestWithinAcceptsDotDotPrefixedComponent(t *testing.T) {
	root := mustAbs(t, "/tmp/foo")
	// A filename or directory that merely STARTS with ".." is not a
	// parent-traversal segment.
	if !Within(root, mustAbs(t, "/tmp/foo/..hidden")) {
		t.Error("Within rejected legitimate ..hidden filename as a parent escape")
	}
	if !Within(root, mustAbs(t, "/tmp/foo/..config/file.go")) {
		t.Error("Within rejected legitimate ..config intermediate dir as a parent escape")
	}
}

func TestWithinRejectsParentEscape(t *testing.T) {
	root := mustAbs(t, "/tmp/foo")
	// filepath.Rel from /tmp/foo to /tmp/bar is "../bar".
	if Within(root, mustAbs(t, "/tmp/bar")) {
		t.Error("Within accepted a sibling reached via ../")
	}
}

func TestResolveFailsClosedForNonexistent(t *testing.T) {
	_, err := Resolve(filepath.Join(t.TempDir(), "does-not-exist"))
	if err == nil {
		t.Fatal("Resolve should fail (return error) for a non-existent path")
	}
}

func TestResolveResolvesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	got, err := Resolve(link)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", link, err)
	}
	wantReal, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if got != wantReal {
		t.Errorf("Resolve(%q) = %q, want %q (symlink should resolve to target)", link, got, wantReal)
	}
}

func TestIsWithinBasicContainment(t *testing.T) {
	root := mustAbs(t, "/tmp/foo")
	cases := []struct {
		path string
		want bool
	}{
		{mustAbs(t, "/tmp/foo/a.go"), true},
		{mustAbs(t, "/tmp/foobar/a.go"), false},
		{mustAbs(t, "/etc/passwd"), false},
	}
	for _, tc := range cases {
		if got := IsWithin(tc.path, root); got != tc.want {
			t.Errorf("IsWithin(%q, %q) = %v, want %v", tc.path, root, got, tc.want)
		}
	}
}

func TestIsWithinTrailingSeparator(t *testing.T) {
	root := mustAbs(t, "/tmp/foo") + string(filepath.Separator)
	if !IsWithin(mustAbs(t, "/tmp/foo/sub/file.go"), root) {
		t.Error("IsWithin with trailing-separator root rejected legitimate descendant")
	}
	if IsWithin(mustAbs(t, "/tmp/foobar/baz"), root) {
		t.Error("IsWithin with trailing-separator root accepted sibling /tmp/foobar/baz")
	}
}

func TestIsWithinCleansDotPath(t *testing.T) {
	root := mustAbs(t, "/tmp/foo")
	noisy := mustAbs(t, "/tmp/foo/./sub/../sub/file.go")
	if !IsWithin(noisy, root) {
		t.Errorf("IsWithin(%q, %q) = false, want true (dot-segments should be cleaned)", noisy, root)
	}
}

func TestIsWithinRejectsParentEscape(t *testing.T) {
	root := mustAbs(t, "/tmp/foo")
	escape := mustAbs(t, "/tmp/foo/../bar/file.go")
	if IsWithin(escape, root) {
		t.Errorf("IsWithin(%q, %q) = true, want false (.. escape must be rejected after cleaning)", escape, root)
	}
}

func TestIsWithinSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	insideRoot := filepath.Join(dir, "root")
	outside := filepath.Join(dir, "outside")
	if err := os.MkdirAll(insideRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(insideRoot, "link.txt")
	if err := os.Symlink(secret, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if IsWithin(link, insideRoot) {
		t.Errorf("IsWithin(%q, %q) = true, want false (symlink resolving outside root must be rejected)", link, insideRoot)
	}
}

func TestIsWithinAcceptsDotDotPrefixedFilename(t *testing.T) {
	root := mustAbs(t, "/tmp/foo")
	if !IsWithin(mustAbs(t, "/tmp/foo/..hidden"), root) {
		t.Error("IsWithin rejected legitimate ..hidden filename")
	}
	if !IsWithin(mustAbs(t, "/tmp/foo/..config/file.go"), root) {
		t.Error("IsWithin rejected legitimate ..config intermediate dir")
	}
}

func TestIsWithinRelativePathInput(t *testing.T) {
	tmpDir := t.TempDir()
	resolvedTmp, err := filepath.EvalSymlinks(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(resolvedTmp, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "file.go")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir(resolvedTmp); err != nil {
		t.Fatal(err)
	}
	if !IsWithin("sub/file.go", resolvedTmp) {
		t.Error("IsWithin(relative, root) = false, want true (relative path should resolve under root)")
	}
}
