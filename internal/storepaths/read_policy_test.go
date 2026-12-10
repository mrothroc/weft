package storepaths

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanonicalStorePath(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".weft")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "config.json")
	if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "sdlc.db")
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	leaf := filepath.Join(root, "leaf")
	if err := os.Symlink(db, leaf); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	rootAlias := filepath.Join(t.TempDir(), "root-alias")
	if err := os.Symlink(root, rootAlias); err != nil {
		t.Fatal(err)
	}
	typoAlias := filepath.Join(root, "typo-alias")
	if err := os.Symlink(db+"b", typoAlias); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, selected string
		want           bool
	}{
		{"canonical", db, true}, {"parent-alias", filepath.Join(alias, "sdlc.db"), true},
		{"leaf-alias", leaf, true}, {"typo", db + "b", false},
		{"relative", filepath.Join(".weft", "sdlc.db"), true},
		{"dot-segments", root + "/.weft/../.weft/sdlc.db", true},
		{"root-alias", filepath.Join(rootAlias, ".weft", "sdlc.db"), true},
		{"noncanonical-leaf-alias", typoAlias, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, matches, initialized, err := canonicalStorePath(tc.selected, root, os.Stat)
			got := matches && initialized
			if err != nil || got != tc.want {
				t.Fatalf("canonical=%t err=%v; want %t", got, err, tc.want)
			}
		})
	}
	loop := filepath.Join(root, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	if _, matches, initialized, err := canonicalStorePath(loop, root, os.Stat); err == nil || (matches && initialized) {
		t.Fatalf("symlink loop accepted: %t %v", matches && initialized, err)
	}
	denied := func(path string) (os.FileInfo, error) {
		return nil, &os.PathError{Op: "stat", Path: path, Err: os.ErrPermission}
	}
	if _, matches, initialized, err := canonicalStorePath(db, root, denied); (matches && initialized) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("marker permission error hidden: %t %v", matches && initialized, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	for _, directoryMarker := range []bool{false, true} {
		if directoryMarker {
			if err := os.Mkdir(marker, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if _, matches, initialized, err := canonicalStorePath(db, root, os.Stat); (matches && initialized) || err != nil {
			t.Fatalf("invalid marker accepted: %t %v", matches && initialized, err)
		}
	}
}

func TestEvaluateRead(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, DirName)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "config.json")
	if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	canonical := ForProjectStore("", root).ProjectDB()
	for _, tc := range []struct {
		name, selected, root     string
		absent, allowed, refusal bool
	}{
		{"canonical", canonical, root, true, true, false},
		{"typo", canonical + "b", root, true, false, true},
		{"missing-parents", filepath.Join(root, "missing", "deep", "store"), root, true, false, true},
		{"no-root", canonical, "", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, err := EvaluateRead(tc.selected, tc.root, os.Stat)
			var refused *ExpectedStoreRefusal
			if policy.Absent != tc.absent || policy.CanonicalAbsent != tc.allowed || errors.As(err, &refused) != tc.refusal {
				t.Fatalf("policy=%+v err=%v", policy, err)
			}
			if refused != nil && tc.root != "" && (!strings.Contains(err.Error(), tc.selected) || refused.Canonical != canonical) {
				t.Fatalf("missing paths: %v", err)
			}
			if _, err := os.Stat(tc.selected); !os.IsNotExist(err) {
				t.Fatalf("policy created store: %v", err)
			}
		})
	}
	if err := os.WriteFile(canonical, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	policy, err := EvaluateRead(canonical, root, os.Stat)
	if err != nil || policy.Absent || policy.CanonicalAbsent {
		t.Fatalf("existing policy=%+v err=%v", policy, err)
	}
	denied := func(path string) (os.FileInfo, error) {
		return nil, &os.PathError{Op: "stat", Path: path, Err: os.ErrPermission}
	}
	if _, err := EvaluateRead(canonical, root, denied); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permission hidden: %v", err)
	}
}

func TestEvaluateRead_PresentFallback(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, DirName), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, DirName, "config.json")
	if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	canonical := ForProjectStore("", root).ProjectDB()
	for _, path := range []string{canonical, canonical + "b"} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		policy, err := EvaluateRead(path, root, os.Stat)
		if err != nil || policy.Absent || policy.AllowEmptyWhenAbsent != (path == canonical) {
			t.Fatalf("present fallback=%+v err=%v", policy, err)
		}
		if path != canonical && (!strings.Contains(policy.RefusalMessage, path) || !strings.Contains(policy.RefusalMessage, canonical)) {
			t.Fatalf("fallback lacks paths: %+v", policy)
		}
	}
	stat := func(path string) (os.FileInfo, error) {
		if path == marker {
			return nil, os.ErrPermission
		}
		return os.Stat(path)
	}
	policy, err := EvaluateRead(canonical, root, stat)
	if err != nil || policy.AllowEmptyWhenAbsent || !strings.Contains(policy.RefusalMessage, "permission") {
		t.Fatalf("marker fallback changed existing-file posture: %+v %v", policy, err)
	}
}

func TestNormalizeStorePath_PreservesExistingBehavior(t *testing.T) {
	root := t.TempDir()
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	target := filepath.Join(root, "missing", "store.db")
	if err = os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	got, err := NormalizeStorePath(alias)
	if err != nil || got != filepath.Join(physical, "missing", "store.db") {
		t.Fatalf("missing symlink suffix: %s %v", got, err)
	}
	old, err := normalizeStorePath(alias, 0)
	if err != nil || old != got {
		t.Fatalf("export changed normalizer behavior: %s %v", old, err)
	}
}
