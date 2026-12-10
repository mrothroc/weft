package pathutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOpenOrCreateRootFileSequence(t *testing.T) {
	missing := fmt.Errorf("missing: %w", os.ErrNotExist)
	exists := fmt.Errorf("competitor: %w", os.ErrExist)
	denied := fmt.Errorf("denied: %w", os.ErrPermission)
	const flags = os.O_RDWR | os.O_APPEND
	const exclusive = flags | os.O_CREATE | os.O_EXCL
	type step struct {
		flags int
		err   error
	}
	for _, tc := range []struct {
		name    string
		steps   []step
		wantErr error
	}{
		{"existing", []step{{flags, nil}}, nil},
		{"create", []step{{flags, missing}, {exclusive, nil}}, nil},
		{"competitor", []step{{flags, missing}, {exclusive, exists}, {flags, nil}}, nil},
		{"initial-permission", []step{{flags, denied}}, denied},
		{"initial-exists", []step{{flags, exists}}, exists},
		{"create-permission", []step{{flags, missing}, {exclusive, denied}}, denied},
		{"create-not-exist", []step{{flags, missing}, {exclusive, missing}}, missing},
		{"reopen-permission", []step{{flags, missing}, {exclusive, exists}, {flags, denied}}, denied},
		{"deleted-before-reopen", []step{{flags, missing}, {exclusive, exists}, {flags, missing}}, missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			marker := new(os.File) // Identity token only: the fake opens no descriptors.
			open := func(name string, gotFlags int, perm os.FileMode) (*os.File, error) {
				t.Helper()
				if calls >= len(tc.steps) {
					t.Fatalf("unexpected open %d: no retry is allowed", calls+1)
				}
				want := tc.steps[calls]
				calls++
				if name != "enrollment.lock" || gotFlags != want.flags || perm != 0600 {
					t.Errorf("open %d: name=%q flags=%#x perm=%#o; want name=enrollment.lock flags=%#x perm=0600",
						calls, name, gotFlags, perm, want.flags)
				}
				if want.err != nil {
					return nil, want.err
				}
				return marker, nil
			}
			file, err := openOrCreateRootFile(open, "enrollment.lock", flags, 0600)
			if calls != len(tc.steps) {
				t.Errorf("open count=%d, want %d", calls, len(tc.steps))
			}
			if tc.wantErr == nil {
				if err != nil || file != marker {
					t.Fatalf("expected successful open: file=%p err=%v", file, err)
				}
				return
			}
			if file != nil || !errors.Is(err, tc.wantErr) {
				t.Fatalf("cause lost: file=%p err=%v, want errors.Is(%v)", file, err, tc.wantErr)
			}
			if err == tc.wantErr || !strings.Contains(err.Error(), "enrollment.lock") {
				t.Errorf("error lacks wrapped operation/name context: %v", err)
			}
		})
	}
}

func TestOpenOrCreateRootFileRejectsCreationFlags(t *testing.T) {
	for _, flags := range []int{os.O_CREATE, os.O_EXCL, os.O_CREATE | os.O_EXCL} {
		t.Run(fmt.Sprintf("flags-%x", flags), func(t *testing.T) {
			open := func(string, int, os.FileMode) (*os.File, error) {
				t.Fatal("invalid extra flags reached the filesystem")
				return nil, nil
			}
			file, err := openOrCreateRootFile(open, "enrollment.lock", flags|os.O_RDWR, 0600)
			if file != nil || !errors.Is(err, os.ErrInvalid) {
				t.Fatalf("expected invalid extra flags: file=%p err=%v", file, err)
			}
			var pathErr *os.PathError
			if !errors.As(err, &pathErr) || pathErr.Path != "enrollment.lock" {
				t.Fatalf("missing invalid-flags path context: %v", err)
			}
		})
	}
}

func TestOpenOrCreateRootFileTempRoot(t *testing.T) {
	t.Run("existing", func(t *testing.T) {
		dir, root := rootFileTestRoot(t)
		path := filepath.Join(dir, "enrollment.lock")
		if err := os.WriteFile(path, []byte("retain this inode and content"), 0640); err != nil {
			t.Fatal(err)
		}
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := OpenOrCreateRootFile(root, "enrollment.lock", os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		after, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		if err != nil || string(data) != "retain this inode and content" || !os.SameFile(before, after) || before.Mode() != after.Mode() {
			t.Fatalf("existing file changed: data=%q err=%v before=%v after=%v", data, err, before, after)
		}
	})
	t.Run("new", func(t *testing.T) {
		_, root := rootFileTestRoot(t)
		file, err := OpenOrCreateRootFile(root, "enrollment.lock", os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		info, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
			t.Fatalf("new file mode=%v, want regular owner-only file", info.Mode())
		}
	})
	t.Run("directory", func(t *testing.T) {
		_, root := rootFileTestRoot(t)
		if err := root.Mkdir("enrollment.lock", 0700); err != nil {
			t.Fatal(err)
		}
		file, err := OpenOrCreateRootFile(root, "enrollment.lock", os.O_RDWR, 0600)
		if file != nil {
			_ = file.Close()
		}
		if err == nil {
			t.Fatal("O_RDWR on a directory succeeded")
		}
	})
	t.Run("missing-parent", func(t *testing.T) {
		dir, root := rootFileTestRoot(t)
		file, err := OpenOrCreateRootFile(root, "missing/enrollment.lock", os.O_RDWR, 0600)
		if file != nil {
			_ = file.Close()
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing parent cause lost: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("helper created a parent directory: %v", err)
		}
	})
}

func TestOpenOrCreateRootFileSymlinks(t *testing.T) {
	for _, target := range []string{"existing", "dangling", "escape"} {
		t.Run(target, func(t *testing.T) {
			dir, root := rootFileTestRoot(t)
			linkTarget := "target"
			if target == "escape" {
				linkTarget = filepath.Join(t.TempDir(), "outside")
			}
			if target != "dangling" {
				path := linkTarget
				if target == "existing" {
					path = filepath.Join(dir, linkTarget)
				}
				if err := os.WriteFile(path, []byte("retained target"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(linkTarget, filepath.Join(dir, "enrollment.lock")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			file, err := OpenOrCreateRootFile(root, "enrollment.lock", os.O_RDWR, 0600)
			if file != nil {
				defer func() { _ = file.Close() }()
			}
			switch target {
			case "existing":
				if err != nil {
					t.Fatal(err)
				}
				data, readErr := io.ReadAll(file)
				if readErr != nil || string(data) != "retained target" {
					t.Fatalf("contained target changed: %q %v", data, readErr)
				}
			case "dangling":
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("dangling link: want not-exist from final reopen, got %v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, linkTarget)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("created through dangling leaf symlink: %v", err)
				}
			case "escape":
				if err == nil {
					t.Error("Root confinement allowed an escaping symlink")
				}
				data, readErr := os.ReadFile(linkTarget)
				if readErr != nil || string(data) != "retained target" {
					t.Fatalf("outside target changed: %q %v", data, readErr)
				}
			}
		})
	}
}

func rootFileTestRoot(t *testing.T) (string, *os.Root) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return dir, root
}
