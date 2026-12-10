package runtimepath

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These assertions independently characterize the historical default, including
// HOME aliases. They are not operational path constructors.
func TestRuntimeLayoutDefaultExpectations(t *testing.T) {
	home := t.TempDir()
	alias := filepath.Join(t.TempDir(), "home-alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{home, alias} {
		t.Setenv("HOME", h)
		t.Setenv("USERPROFILE", h)
		t.Setenv("WEFT_RUNTIME_DIR", "")
		layout, err := Current()
		if err != nil {
			t.Fatal(err)
		}
		if layout.Root != filepath.Join(h, ".weft", "runtime") {
			t.Fatalf("default root = %q", layout.Root)
		}
		if layout.Workers() != filepath.Join(h, ".weft", "runtime", "workers") {
			t.Fatalf("default workers = %q", layout.Workers())
		}
		if layout.Overridden {
			t.Fatal("default marked overridden")
		}
		if _, err := os.Stat(layout.Root); !os.IsNotExist(err) {
			t.Fatalf("resolver wrote default: %v", err)
		}
	}
}

func TestRuntimeLayoutResolve(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pool")
	layout, err := Resolve(root, "") // An override must not require HOME.
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(canonical, "pool")
	if layout.Root != want || !layout.Overridden {
		t.Fatalf("layout = %+v, want %q", layout, want)
	}
	for name, path := range map[string]string{"workers": layout.Workers(), "workspaces": layout.Workspaces(), "worktree-prune-reports": layout.PruneReports(), "cache/bundled-plugins-v2": layout.BundledCache()} {
		if path != filepath.Join(want, filepath.FromSlash(name)) {
			t.Fatalf("%s = %s", name, path)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("resolver created root: %v", err)
	}
	for _, bad := range []string{"relative", " ", "~/pool", "/", "bad\x00path"} {
		if _, err := Resolve(bad, t.TempDir()); err == nil {
			t.Errorf("accepted invalid override %q", bad)
		}
	}
	if _, err := Resolve("", "relative"); err == nil {
		t.Fatal("accepted relative HOME")
	}
}

func TestRuntimeOverrideRootPermissions(t *testing.T) {
	root := filepath.Join(t.TempDir(), "parent", "pool")
	layout, err := Resolve(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRoot(layout); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatalf("root mode = %s", info.Mode())
	}
	if err := EnsureRoot(layout); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, refusal := Resolve(file, "")
	if refusal == nil {
		t.Fatal("file root accepted")
	}
	for _, want := range []string{file, "mode 0600", "replace", "real directory", "chmod 0700 " + file} {
		if !strings.Contains(refusal.Error(), want) {
			t.Fatalf("file refusal missing %q: %v", want, refusal)
		}
	}
}

func TestRuntimeOverrideRefusesNot0700(t *testing.T) {
	for _, mode := range []os.FileMode{0750, 0755, 0770, 0707, 0777, 0702} {
		t.Run(fmt.Sprintf("refused_not_0700_%04o", mode), func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, mode); err != nil {
				t.Fatal(err)
			}
			_, resolveErr := Resolve(root, t.TempDir())
			if resolveErr == nil {
				t.Fatalf("accepted not-0700 root %04o", mode)
			}
			for _, want := range []string{root, fmt.Sprintf("mode %04o", mode), "must be 0700", "chmod 0700 " + root} {
				if !strings.Contains(resolveErr.Error(), want) {
					t.Fatalf("refusal missing %q: %v", want, resolveErr)
				}
			}
			info, err := os.Lstat(root)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != mode {
				t.Fatal("resolver silently repaired root permissions")
			}
		})
	}
}

func TestRuntimeOverrideRejectsSymlinkRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Fatal(err)
	}
	_, refusal := Resolve(root, t.TempDir())
	if refusal == nil {
		t.Fatal("symlink root accepted")
	}
	info, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{root, fmt.Sprintf("mode %04o", info.Mode().Perm()), "replace", "real directory", "chmod 0700 " + root} {
		if !strings.Contains(refusal.Error(), want) {
			t.Fatalf("symlink refusal missing %q: %v", want, refusal)
		}
	}
}

func TestRuntimeOverrideRejectsChildAliases(t *testing.T) {
	for _, child := range []string{"workers", "workspaces", "worktree-prune-reports", "cache", "cache/bundled-plugins-v2"} {
		for _, inside := range []bool{false, true} {
			name := child + "/outside"
			if inside {
				name = child + "/inside"
			}
			t.Run(name, func(t *testing.T) {
				root := privateTestRoot(t)
				target := t.TempDir()
				if _, err := Resolve(root, ""); err != nil {
					t.Fatal(err)
				}
				if inside {
					target = filepath.Join(root, "target")
					if err := os.Mkdir(target, 0700); err != nil {
						t.Fatal(err)
					}
				}
				dest := filepath.Join(root, filepath.FromSlash(child))
				if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, dest); err != nil {
					t.Fatal(err)
				}
				if _, err := Resolve(root, t.TempDir()); err == nil {
					t.Fatalf("accepted child alias %s", child)
				}
				entries, err := os.ReadDir(target)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 0 {
					t.Fatal("alias target modified")
				}
			})
		}
	}
}

func TestRuntimeOverrideRevalidatesBeforeWrite(t *testing.T) {
	root := privateTestRoot(t)
	layout, err := Resolve(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "workers")); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRoot(layout); err == nil {
		t.Fatal("late child alias accepted")
	}
	if err := ValidateDescendant(layout, filepath.Join(t.TempDir(), "escape")); err == nil {
		t.Fatal("external descendant accepted")
	}
}

func TestRuntimeOverrideRejectsNestedCacheAlias(t *testing.T) {
	root := privateTestRoot(t)
	layout, err := Resolve(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(layout.BundledCache(), 0700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(layout.BundledCache(), "plugin")
	if err := os.Symlink(t.TempDir(), dest); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDescendant(layout, filepath.Join(dest, "version")); err == nil {
		t.Fatal("nested cache alias accepted")
	}
}

func privateTestRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRuntimeOverrideAccepts0700(t *testing.T) {
	for _, mode := range []os.FileMode{0700} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, mode); err != nil {
				t.Fatal(err)
			}
			layout, err := Resolve(root, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := EnsureRoot(layout); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(root)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatalf("existing permissions changed: %v %v", info, err)
			}
		})
	}
}
