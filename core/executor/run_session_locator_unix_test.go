//go:build linux || darwin

package executor

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func canonicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// snapshot records the entries beneath dir so a refusal can prove it created or
// changed nothing there.
func snapshot(t *testing.T, dir string) map[string]os.FileMode {
	t.Helper()
	entries := map[string]os.FileMode{}
	if err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		entries[path] = info.Mode()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

func sameSnapshot(a, b map[string]os.FileMode) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestRetainedSessionDirectoryContainment(t *testing.T) {
	const id = "a/b"
	t.Run("missing suffix is read-only", func(t *testing.T) {
		source := canonicalTemp(t)
		for _, existing := range []string{"", ".weft", ".weft/run-sessions"} {
			if existing != "" {
				if err := os.Mkdir(filepath.Join(source, existing), 0700); err != nil {
					t.Fatal(err)
				}
			}
			directory, _ := RetainedSessionDirectory(source, id)
			before := snapshot(t, source)
			if err := CheckRetainedSessionDirectory(source, id, directory); err != nil {
				t.Fatalf("existing=%q: %v", existing, err)
			}
			if !sameSnapshot(before, snapshot(t, source)) {
				t.Fatalf("existing=%q: read-only check changed the source tree", existing)
			}
		}
	})
	t.Run("existing safe components", func(t *testing.T) {
		source := canonicalTemp(t)
		directory, _ := RetainedSessionDirectory(source, id)
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := CheckRetainedSessionDirectory(source, id, directory); err != nil {
			t.Fatal(err)
		}
	})
	for _, component := range []string{".weft", ".weft/run-sessions", "segment"} {
		for _, target := range []string{"inside", "outside"} {
			t.Run("symlink at "+component+" to "+target, func(t *testing.T) {
				source, outside := canonicalTemp(t), canonicalTemp(t)
				directory, _ := RetainedSessionDirectory(source, id)
				link := filepath.Join(source, component)
				if component == "segment" {
					link = directory
				}
				dest := filepath.Join(outside, "dest")
				if target == "inside" {
					dest = filepath.Join(source, "elsewhere")
				}
				if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(dest, "run-sessions", filepath.Base(directory)), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dest, link); err != nil {
					t.Fatal(err)
				}
				sentinel := snapshot(t, outside)
				if err := CheckRetainedSessionDirectory(source, id, directory); !errors.Is(err, ErrContinuityBindingMismatch) {
					t.Fatalf("symlinked %s accepted: %v", component, err)
				}
				h, err := OpenRetainedSessionDirectory(source, id, directory, true)
				if !errors.Is(err, ErrContinuityBindingMismatch) {
					if h != nil {
						_ = h.Close()
					}
					t.Fatalf("symlinked %s opened for creation: %v", component, err)
				}
				if !sameSnapshot(sentinel, snapshot(t, outside)) {
					t.Fatalf("symlinked %s changed the outside tree", component)
				}
			})
		}
	}
	t.Run("nondirectory component", func(t *testing.T) {
		source := canonicalTemp(t)
		if err := os.WriteFile(filepath.Join(source, ".weft"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		directory, _ := RetainedSessionDirectory(source, id)
		if err := CheckRetainedSessionDirectory(source, id, directory); !errors.Is(err, ErrContinuityBindingMismatch) {
			t.Fatalf("file at .weft accepted: %v", err)
		}
	})
	t.Run("aliased source", func(t *testing.T) {
		real := canonicalTemp(t)
		alias := filepath.Join(canonicalTemp(t), "alias")
		if err := os.Symlink(real, alias); err != nil {
			t.Fatal(err)
		}
		directory, _ := RetainedSessionDirectory(alias, id)
		if err := CheckRetainedSessionDirectory(alias, id, directory); !errors.Is(err, ErrContinuityBindingMismatch) {
			t.Fatalf("aliased source accepted: %v", err)
		}
	})
	t.Run("lexical refusals touch nothing", func(t *testing.T) {
		source := canonicalTemp(t)
		directory, _ := RetainedSessionDirectory(source, id)
		before := snapshot(t, source)
		for _, bad := range []string{filepath.Join(source, ".weft", "run-sessions", id), directory + "x", filepath.Dir(directory), filepath.Join(source, "..", filepath.Base(directory))} {
			if err := CheckRetainedSessionDirectory(source, id, bad); !errors.Is(err, ErrContinuityBindingMismatch) {
				t.Fatalf("%q accepted: %v", bad, err)
			}
			if h, err := OpenRetainedSessionDirectory(source, id, bad, true); !errors.Is(err, ErrContinuityBindingMismatch) {
				if h != nil {
					_ = h.Close()
				}
				t.Fatalf("%q opened for creation: %v", bad, err)
			}
		}
		if err := CheckRetainedSessionDirectory("relative", id, "relative/.weft/run-sessions/x"); !errors.Is(err, ErrContinuityBindingMismatch) {
			t.Fatalf("relative source accepted: %v", err)
		}
		if !sameSnapshot(before, snapshot(t, source)) {
			t.Fatal("lexical refusal changed the source tree")
		}
	})
}

func TestRetainedSessionCreateAndResume(t *testing.T) {
	source := canonicalTemp(t)
	// A private source isolates the missing-suffix rule from the privacy check.
	if err := os.Chmod(source, 0700); err != nil {
		t.Fatal(err)
	}
	directory, _ := RetainedSessionDirectory(source, "a/b")
	if h, err := OpenRetainedSessionDirectory(source, "a/b", directory, false); err == nil {
		_ = h.Close()
		t.Fatal("resume opened a retained directory that does not exist")
	}
	h, err := OpenRetainedSessionDirectory(source, "a/b", directory, true)
	if err != nil {
		t.Fatal(err)
	}
	path, err := h.CreateFile("s.jsonl")
	if err != nil || path != filepath.Join(directory, "s.jsonl") {
		t.Fatal(path, err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if _, err = h.CreateFile("s.jsonl"); err == nil {
		t.Fatal("existing session file overwritten")
	}
	for _, name := range []string{"", ".", "..", "x/y"} {
		if _, err = h.CreateFile(name); !errors.Is(err, ErrContinuityBindingMismatch) {
			t.Fatalf("name %q accepted: %v", name, err)
		}
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = OpenRetainedSessionDirectory(source, "a/b", directory, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if err = h.Verify(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(directory, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = h.CreateFile("t.jsonl"); !errors.Is(err, ErrContinuityBindingMismatch) {
		t.Fatalf("non-private retained directory accepted: %v", err)
	}
}

// A checked component swapped for a symlink between the walk's steps is never
// followed: each open is descriptor-relative and no-follow.
func TestRetainedSessionCreationRefusesComponentSwap(t *testing.T) {
	for _, component := range []string{".weft", "run-sessions"} {
		t.Run(component, func(t *testing.T) {
			source, outside := canonicalTemp(t), canonicalTemp(t)
			directory, _ := RetainedSessionDirectory(source, "a/b")
			// outside starts empty: a followed swap would create components there.
			sentinel := snapshot(t, outside)
			h, err := openRetainedSessionDirectory(source, "a/b", directory, true, func(part string) {
				if part != component {
					return
				}
				path := filepath.Join(source, ".weft")
				if component == "run-sessions" {
					path = filepath.Join(path, "run-sessions")
				}
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Error(err)
				}
			})
			if h != nil {
				_ = h.Close()
			}
			if !errors.Is(err, ErrContinuityBindingMismatch) {
				t.Fatalf("swapped %s followed: %v", component, err)
			}
			if !sameSnapshot(sentinel, snapshot(t, outside)) {
				t.Fatalf("swapped %s changed the outside tree", component)
			}
		})
	}
}

// A pinned directory whose absolute name is re-pointed after the walk must not be
// handed to an engine: the name would no longer resolve to the pinned directory.
func TestRetainedSessionVerifyDetectsRepointedName(t *testing.T) {
	source := canonicalTemp(t)
	directory, _ := RetainedSessionDirectory(source, "a/b")
	h, err := OpenRetainedSessionDirectory(source, "a/b", directory, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	weft := filepath.Join(source, ".weft")
	if err = os.Rename(weft, weft+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(weft+"-moved", weft); err != nil {
		t.Fatal(err)
	}
	if path, err := h.CreateFile("s.jsonl"); !errors.Is(err, ErrContinuityBindingMismatch) {
		t.Fatalf("re-pointed retained directory handed out %q: %v", path, err)
	}
}
