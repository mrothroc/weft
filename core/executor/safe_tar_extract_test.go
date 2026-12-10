package executor

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeTar builds an uncompressed tar archive in memory from the given entries.
func makeTar(t *testing.T, entries []tarEntry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.Name,
			Mode:     e.Mode,
			Size:     int64(len(e.Body)),
			Typeflag: e.Typeflag,
			Linkname: e.Linkname,
		}
		if hdr.Mode == 0 && hdr.Typeflag == tar.TypeReg {
			hdr.Mode = 0o644
		}
		if hdr.Typeflag == tar.TypeDir {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", e.Name, err)
		}
		if len(e.Body) > 0 {
			if _, err := tw.Write([]byte(e.Body)); err != nil {
				t.Fatalf("write tar body %q: %v", e.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	return &buf
}

type tarEntry struct {
	Name     string
	Body     string
	Mode     int64
	Typeflag byte
	Linkname string
}

func assertPathDoesNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist, stat err = %v", path, err)
	}
}

// setupWorkspaceAndOutside creates a "workspace" extraction target and a
// sibling "outside" directory under a fresh temp dir, returning both paths.
// Used by escape regressions that must prove no file lands outside the
// workspace.
func setupWorkspaceAndOutside(t *testing.T) (dir, outsideDir string) {
	t.Helper()
	base := t.TempDir()
	dir = filepath.Join(base, "workspace")
	outsideDir = filepath.Join(base, "outside")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("create outside dir: %v", err)
	}
	return dir, outsideDir
}

// assertExtractRejectedNoEscape runs SafeTarExtract and asserts it returned an
// error whose message contains one of wantSubstrs, and that outsidePath was not
// written.
func assertExtractRejectedNoEscape(t *testing.T, buf *bytes.Buffer, dir, outsidePath string, wantSubstrs ...string) {
	t.Helper()
	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for unsafe tar entry, got nil")
	}
	matched := false
	for _, s := range wantSubstrs {
		if strings.Contains(err.Error(), s) {
			matched = true
			break
		}
	}
	if !matched {
		t.Errorf("error should contain one of %v, got: %v", wantSubstrs, err)
	}
	assertPathDoesNotExist(t, outsidePath)
}

// --- Adversarial tests ---

func TestSafeTarExtract_RejectsPathTraversal(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "workspace")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	outsidePath := filepath.Join(base, "escape.txt")
	buf := makeTar(t, []tarEntry{
		{Name: "../escape.txt", Body: "pwned", Typeflag: tar.TypeReg},
	})
	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for path traversal, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe tar entry") {
		t.Errorf("error should mention unsafe tar entry, got: %v", err)
	}
	if !strings.Contains(err.Error(), "path traversal") {
		t.Errorf("error should mention path traversal, got: %v", err)
	}
	assertPathDoesNotExist(t, outsidePath)
}

func TestSafeTarExtract_RejectsAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	outsidePath := filepath.Join(t.TempDir(), "absolute-escape.txt")
	buf := makeTar(t, []tarEntry{
		{Name: outsidePath, Body: "pwned", Typeflag: tar.TypeReg},
	})
	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for absolute path, got nil")
	}
	if !strings.Contains(err.Error(), "absolute path") {
		t.Errorf("error should mention absolute path, got: %v", err)
	}
	assertPathDoesNotExist(t, outsidePath)
}

func TestSafeTarExtract_RejectsSymlinkEscape(t *testing.T) {
	dir, outsideDir := setupWorkspaceAndOutside(t)
	outsidePath := filepath.Join(outsideDir, "pwn.txt")
	buf := makeTar(t, []tarEntry{
		{Name: "evil-link", Typeflag: tar.TypeSymlink, Linkname: outsideDir},
		{Name: "evil-link/pwn.txt", Body: "pwned", Typeflag: tar.TypeReg},
	})
	assertExtractRejectedNoEscape(t, buf, dir, outsidePath, "unsafe symlink")
}

func TestSafeTarExtract_RejectsSymlinkChainEscape(t *testing.T) {
	dir := t.TempDir()
	// Create a symlink to parent, then try to write through it.
	buf := makeTar(t, []tarEntry{
		{Name: "escape-link", Typeflag: tar.TypeSymlink, Linkname: ".."},
	})
	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for symlink chain escape, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe symlink") {
		t.Errorf("error should mention unsafe symlink, got: %v", err)
	}
}

func TestSafeTarExtract_RejectsHardlinkEscape(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "evil-hardlink", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
	})
	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for hardlink escape, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe hardlink") {
		t.Errorf("error should mention unsafe hardlink, got: %v", err)
	}
}

func TestSafeTarExtract_RejectsRelativeSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "subdir/", Typeflag: tar.TypeDir},
		{Name: "subdir/escape", Typeflag: tar.TypeSymlink, Linkname: "../../etc/passwd"},
	})
	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for relative symlink escape, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe symlink") {
		t.Errorf("error should mention unsafe symlink, got: %v", err)
	}
}

func TestSafeTarExtract_RejectsSymlinkUnderAliasedParentEscape(t *testing.T) {
	dir, outsideDir := setupWorkspaceAndOutside(t)
	outsidePath := filepath.Join(outsideDir, "newdir", "pwn.txt")

	// "in" aliases the workspace root, "in/escape" then escapes through that
	// alias, and the final entry tries to write through the escaping link.
	buf := makeTar(t, []tarEntry{
		{Name: "in", Typeflag: tar.TypeSymlink, Linkname: "."},
		{Name: "in/escape", Typeflag: tar.TypeSymlink, Linkname: "../outside"},
		{Name: "escape/newdir/pwn.txt", Body: "pwned", Typeflag: tar.TypeReg},
	})

	assertExtractRejectedNoEscape(t, buf, dir, outsidePath, "unsafe symlink", "unsafe tar entry")
}

func TestSafeTarExtract_RejectsPreexistingSymlinkEscapeWithMissingChild(t *testing.T) {
	dir, outsideDir := setupWorkspaceAndOutside(t)
	if err := os.Symlink(outsideDir, filepath.Join(dir, "escape")); err != nil {
		t.Fatalf("preseed escape symlink: %v", err)
	}
	outsidePath := filepath.Join(outsideDir, "newdir", "pwn.txt")

	buf := makeTar(t, []tarEntry{
		{Name: "escape/newdir/pwn.txt", Body: "pwned", Typeflag: tar.TypeReg},
	})

	assertExtractRejectedNoEscape(t, buf, dir, outsidePath, "unsafe tar entry")
}

func TestSafeTarExtract_RejectsSymlinkChainWriteThroughMissingParent(t *testing.T) {
	dir, outsideDir := setupWorkspaceAndOutside(t)
	outsidePath := filepath.Join(outsideDir, "newdir", "pwn.txt")

	// Same shape as the aliased-parent case, but the final write goes through
	// the still-symlinked "in/escape" path with a not-yet-existing tail.
	buf := makeTar(t, []tarEntry{
		{Name: "in", Typeflag: tar.TypeSymlink, Linkname: "."},
		{Name: "in/escape", Typeflag: tar.TypeSymlink, Linkname: "../outside"},
		{Name: "in/escape/newdir/pwn.txt", Body: "pwned", Typeflag: tar.TypeReg},
	})

	assertExtractRejectedNoEscape(t, buf, dir, outsidePath, "unsafe symlink", "unsafe tar entry")
}

// TestSafeTarExtract_RejectsHardlinkMissingTarget exercises the hardlink
// branch where filepath.EvalSymlinks fails because the target does not exist
// on disk. The Linkname is lexically clean and inside the workspace, so it
// passes validateTarEntryPath and reaches the resolution step. The fail-closed
// posture must abort extraction (matching the symlink/regular-file paths)
// rather than skip the entry.
func TestSafeTarExtract_RejectsHardlinkMissingTarget(t *testing.T) {
	dir := t.TempDir()
	targetPath := filepath.Join(dir, "dangling-hardlink")
	buf := makeTar(t, []tarEntry{
		{Name: "dangling-hardlink", Typeflag: tar.TypeLink, Linkname: "missing/target.txt"},
	})

	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for hardlink with missing target, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe hardlink") {
		t.Errorf("error should mention unsafe hardlink, got: %v", err)
	}
	assertPathDoesNotExist(t, targetPath)
}

// TestSafeTarExtract_RejectsHardlinkThroughPreexistingSymlinkEscape exercises
// the hardlink branch where filepath.EvalSymlinks succeeds but resolves the
// target OUTSIDE the workspace via a preexisting symlink. The Linkname is
// lexically clean and inside the workspace, so it passes validateTarEntryPath;
// only the resolved on-disk path escapes. The fail-closed posture must abort
// extraction and create no out-of-workspace hardlink.
func TestSafeTarExtract_RejectsHardlinkThroughPreexistingSymlinkEscape(t *testing.T) {
	dir, outsideDir := setupWorkspaceAndOutside(t)
	outsidePath := filepath.Join(outsideDir, "real.txt")
	if err := os.WriteFile(outsidePath, []byte("outside"), 0o644); err != nil {
		t.Fatalf("write outside target: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(dir, "escape")); err != nil {
		t.Fatalf("preseed escape symlink: %v", err)
	}

	targetPath := filepath.Join(dir, "evil-hardlink")
	buf := makeTar(t, []tarEntry{
		{Name: "evil-hardlink", Typeflag: tar.TypeLink, Linkname: "escape/real.txt"},
	})

	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for hardlink resolving outside workspace, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe hardlink") {
		t.Errorf("error should mention unsafe hardlink, got: %v", err)
	}
	assertPathDoesNotExist(t, targetPath)
}

func TestSafeTarExtract_RejectsHardlinkPathTraversal(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "evil", Typeflag: tar.TypeLink, Linkname: "../../etc/shadow"},
	})
	err := SafeTarExtract(buf, dir)
	if err == nil {
		t.Fatal("expected error for hardlink path traversal, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe hardlink") {
		t.Errorf("error should mention unsafe hardlink, got: %v", err)
	}
}

// --- Positive tests ---

func TestSafeTarExtract_ValidArchive(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "src/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "src/main.go", Body: "package main\n", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "README.md", Body: "# Hello\n", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "src/lib/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "src/lib/util.go", Body: "package lib\n", Typeflag: tar.TypeReg, Mode: 0o644},
	})

	if err := SafeTarExtract(buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed on valid archive: %v", err)
	}

	// Verify files exist with correct content.
	tests := []struct {
		path    string
		content string
	}{
		{"src/main.go", "package main\n"},
		{"README.md", "# Hello\n"},
		{"src/lib/util.go", "package lib\n"},
	}
	for _, tc := range tests {
		got, err := os.ReadFile(filepath.Join(dir, tc.path))
		if err != nil {
			t.Errorf("read %s: %v", tc.path, err)
			continue
		}
		if string(got) != tc.content {
			t.Errorf("%s content = %q, want %q", tc.path, got, tc.content)
		}
	}
}

func TestSafeTarExtract_ValidIntraWorkspaceSymlink(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "real.txt", Body: "real content", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "link.txt", Typeflag: tar.TypeSymlink, Linkname: "real.txt"},
	})

	if err := SafeTarExtract(buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed on valid symlink archive: %v", err)
	}

	// Verify symlink exists and points to the right place.
	linkPath := filepath.Join(dir, "link.txt")
	target, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("readlink %s: %v", linkPath, err)
	}
	if target != "real.txt" {
		t.Errorf("symlink target = %q, want %q", target, "real.txt")
	}

	// Verify we can read through the symlink.
	got, err := os.ReadFile(linkPath)
	if err != nil {
		t.Fatalf("read through symlink: %v", err)
	}
	if string(got) != "real content" {
		t.Errorf("symlink content = %q, want %q", got, "real content")
	}
}

func TestSafeTarExtract_ValidSymlinkToSubdirThenWriteThroughIt(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "realsubdir/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "realsubdir"},
		{Name: "link/file.txt", Body: "safe content", Typeflag: tar.TypeReg, Mode: 0o644},
	})

	if err := SafeTarExtract(buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed on safe symlink write-through: %v", err)
	}

	linkPath := filepath.Join(dir, "link")
	target, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("readlink %s: %v", linkPath, err)
	}
	if target != "realsubdir" {
		t.Errorf("symlink target = %q, want %q", target, "realsubdir")
	}

	got, err := os.ReadFile(filepath.Join(dir, "realsubdir", "file.txt"))
	if err != nil {
		t.Fatalf("read file written through safe symlink: %v", err)
	}
	if string(got) != "safe content" {
		t.Errorf("file content = %q, want %q", got, "safe content")
	}
}

// TestSafeTarExtract_ValidIntraWorkspaceHardlink pins the allowed hardlink
// success path: a hardlink whose target is a real file inside the workspace
// must still be created. This guards the fail-closed hardlink change from
// accidentally rejecting legitimate intra-workspace hardlinks.
func TestSafeTarExtract_ValidIntraWorkspaceHardlink(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "real.txt", Body: "real content", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "hardlink.txt", Typeflag: tar.TypeLink, Linkname: "real.txt"},
	})

	if err := SafeTarExtract(buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed on valid intra-workspace hardlink: %v", err)
	}

	realPath := filepath.Join(dir, "real.txt")
	linkPath := filepath.Join(dir, "hardlink.txt")

	got, err := os.ReadFile(linkPath)
	if err != nil {
		t.Fatalf("read hardlink: %v", err)
	}
	if string(got) != "real content" {
		t.Errorf("hardlink content = %q, want %q", got, "real content")
	}

	realInfo, err := os.Stat(realPath)
	if err != nil {
		t.Fatalf("stat real.txt: %v", err)
	}
	linkInfo, err := os.Stat(linkPath)
	if err != nil {
		t.Fatalf("stat hardlink.txt: %v", err)
	}
	if !os.SameFile(realInfo, linkInfo) {
		t.Errorf("hardlink.txt should be the same inode as real.txt")
	}
}

// TestSafeTarExtract_SymlinkWithImplicitParent proves a symlink entry whose
// parent directory is only implicit in the archive (no explicit dir entry) is
// extracted successfully. Before parent creation was added to the symlink
// branch, os.Symlink failed with ENOENT on the missing parent.
func TestSafeTarExtract_SymlinkWithImplicitParent(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "real.txt", Body: "real content", Typeflag: tar.TypeReg, Mode: 0o644},
		// No "sub/" dir entry; the parent must be created implicitly.
		{Name: "sub/link.txt", Typeflag: tar.TypeSymlink, Linkname: "../real.txt"},
	})

	if err := SafeTarExtract(buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed on symlink with implicit parent: %v", err)
	}

	linkPath := filepath.Join(dir, "sub", "link.txt")
	target, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("readlink %s: %v", linkPath, err)
	}
	if target != "../real.txt" {
		t.Errorf("symlink target = %q, want %q", target, "../real.txt")
	}

	got, err := os.ReadFile(linkPath)
	if err != nil {
		t.Fatalf("read through symlink: %v", err)
	}
	if string(got) != "real content" {
		t.Errorf("symlink content = %q, want %q", got, "real content")
	}
}

// TestSafeTarExtract_HardlinkWithImplicitParent proves a hardlink entry whose
// parent directory is only implicit in the archive (no explicit dir entry) is
// extracted successfully. Before parent creation was added to the hardlink
// branch, os.Link failed with ENOENT on the missing parent.
func TestSafeTarExtract_HardlinkWithImplicitParent(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "real.txt", Body: "real content", Typeflag: tar.TypeReg, Mode: 0o644},
		// No "sub/" dir entry; the parent must be created implicitly.
		{Name: "sub/hardlink.txt", Typeflag: tar.TypeLink, Linkname: "real.txt"},
	})

	if err := SafeTarExtract(buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed on hardlink with implicit parent: %v", err)
	}

	realPath := filepath.Join(dir, "real.txt")
	linkPath := filepath.Join(dir, "sub", "hardlink.txt")

	got, err := os.ReadFile(linkPath)
	if err != nil {
		t.Fatalf("read hardlink: %v", err)
	}
	if string(got) != "real content" {
		t.Errorf("hardlink content = %q, want %q", got, "real content")
	}

	realInfo, err := os.Stat(realPath)
	if err != nil {
		t.Fatalf("stat real.txt: %v", err)
	}
	linkInfo, err := os.Stat(linkPath)
	if err != nil {
		t.Fatalf("stat sub/hardlink.txt: %v", err)
	}
	if !os.SameFile(realInfo, linkInfo) {
		t.Errorf("sub/hardlink.txt should be the same inode as real.txt")
	}
}

func TestSafeTarExtract_PreservesPermissions(t *testing.T) {
	dir := t.TempDir()
	buf := makeTar(t, []tarEntry{
		{Name: "script.sh", Body: "#!/bin/sh\necho hello\n", Typeflag: tar.TypeReg, Mode: 0o755},
		{Name: "data.txt", Body: "data", Typeflag: tar.TypeReg, Mode: 0o644},
	})

	if err := SafeTarExtract(buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed: %v", err)
	}

	// Check executable permission.
	info, err := os.Stat(filepath.Join(dir, "script.sh"))
	if err != nil {
		t.Fatalf("stat script.sh: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("script.sh should be executable, mode = %v", info.Mode())
	}

	// Check non-executable permission.
	info, err = os.Stat(filepath.Join(dir, "data.txt"))
	if err != nil {
		t.Fatalf("stat data.txt: %v", err)
	}
	if info.Mode().Perm()&0o111 != 0 {
		t.Errorf("data.txt should not be executable, mode = %v", info.Mode())
	}
}

func TestSafeTarExtract_SkipsDeviceEntries(t *testing.T) {
	dir := t.TempDir()
	// Include a char device entry followed by a regular file.
	// The device entry should be silently skipped.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	// Write a character device entry.
	tw.WriteHeader(&tar.Header{
		Name:     "dev-null",
		Typeflag: tar.TypeChar,
		Mode:     0o666,
		Devmajor: 1,
		Devminor: 3,
	})

	// Write a regular file after it.
	content := "safe content"
	tw.WriteHeader(&tar.Header{
		Name:     "safe.txt",
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Size:     int64(len(content)),
	})
	tw.Write([]byte(content))
	tw.Close()

	if err := SafeTarExtract(&buf, dir); err != nil {
		t.Fatalf("SafeTarExtract failed: %v", err)
	}

	// Device entry should not exist.
	if _, err := os.Stat(filepath.Join(dir, "dev-null")); !os.IsNotExist(err) {
		t.Error("device entry should not have been extracted")
	}

	// Regular file should exist.
	got, err := os.ReadFile(filepath.Join(dir, "safe.txt"))
	if err != nil {
		t.Fatalf("read safe.txt: %v", err)
	}
	if string(got) != content {
		t.Errorf("safe.txt content = %q, want %q", got, content)
	}
}
