package workspacebinding

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestResolvePersistenceAndErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	if name, err := Resolve(root); err != nil || name != "" {
		t.Fatalf("missing: %q %v", name, err)
	}
	if err := Save(&Bindings{Bindings: []Binding{{Name: "parent", Path: root}, {Name: "child", Path: child}}}); err != nil {
		t.Fatal(err)
	}
	if name, err := Resolve(child); err != nil || name != "child" {
		t.Fatalf("nearest ancestor: %q %v", name, err)
	}
	path, err := FilePath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("permissions: %v %v", info, err)
	}
	if err = os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Resolve(root); err == nil {
		t.Fatal("corrupt binding must fail")
	}
	if name, err := Resolve(""); err != nil || name != "" {
		t.Fatalf("empty root must be unbound: %q %v", name, err)
	}
}

func TestSaveRejectsBlankNameWithoutWriting(t *testing.T) {
	for _, name := range []string{"", " \t\n"} {
		t.Run(strconv.Quote(name), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			root := t.TempDir()
			for _, existing := range []bool{false, true} {
				path, err := FilePath()
				if err != nil {
					t.Fatal(err)
				}
				var before []byte
				if existing {
					if err := Save(&Bindings{Bindings: []Binding{{Name: "valid", Path: root}}}); err != nil {
						t.Fatal(err)
					}
					before, err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
				}
				err = Save(&Bindings{Bindings: []Binding{{Name: name, Path: root}}})
				if err == nil || !strings.Contains(err.Error(), "workspace name") {
					t.Errorf("blank name accepted: %q, err=%v", name, err)
				}
				after, readErr := os.ReadFile(path)
				if existing {
					if readErr != nil || string(before) != string(after) {
						t.Errorf("invalid save changed existing file: %s %v", after, readErr)
					}
				} else if !os.IsNotExist(readErr) {
					t.Errorf("invalid save created file: %s %v", after, readErr)
				}
			}
		})
	}
}

func TestDirectoryIdentityIncludesGitStderr(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	_, err := cmd.Output()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected Git error, got %v", err)
	}
	diagnostic := strings.TrimSpace(string(exitErr.Stderr))
	if diagnostic == "" {
		t.Fatal("Git fixture emitted no diagnostic")
	}
	_, _, err = DirectoryIdentity(dir)
	if err == nil || !strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("diagnostic %q missing from %v", diagnostic, err)
	}
	if !errors.As(err, &exitErr) {
		t.Fatalf("lost wrapped Git exit error: %v", err)
	}
	if strings.HasSuffix(err.Error(), "\n") {
		t.Fatalf("stderr was not trimmed: %q", err)
	}
}

func TestResolveUnrelatedBadRecord(t *testing.T) {
	good := t.TempDir()
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("secret-invalid-marker"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Binding{{Name: "", Path: t.TempDir()}, {Name: "broken", Path: broken}, {Name: "missing", Path: filepath.Join(t.TempDir(), "missing")}} {
		t.Run(bad.Name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			// Child forces legacy resolution rather than the exact-path fast path.
			child := filepath.Join(good, "child")
			if err := os.MkdirAll(child, 0700); err != nil {
				t.Fatal(err)
			}
			got, ok, err := ResolveBinding(child, []Binding{bad, {Name: "good", Path: good}})
			// A non-Git cwd cannot share the unrelated record's repository identity.
			want := true
			if err != nil || ok != want || (ok && got.Name != "good") {
				t.Fatalf("unrelated bad record: got=%+v found=%v err=%v", got, ok, err)
			}
			var record map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &record); err != nil {
				t.Fatalf("warning: %s: %v", logs.String(), err)
			}
			if record["level"] != "WARN" || record["path"] != bad.Path || record["name"] != bad.Name || len(record) != 5 {
				t.Fatalf("warning must contain only path/name plus standard log fields: %v", record)
			}
			if strings.Contains(logs.String(), "secret-invalid-marker") {
				t.Fatal("warning leaked record contents")
			}
			got, ok, err = ResolveBinding(good, []Binding{bad, {Name: "good", Path: good}})
			if err != nil || !ok || got.Name != "good" {
				t.Fatalf("healthy exact match lost: %+v %v %v", got, ok, err)
			}
		})
	}
}

func TestSkippedCandidateCannotWiden(t *testing.T) {
	base := t.TempDir()
	child := filepath.Join(base, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	for _, records := range [][]Binding{
		{{Name: "", Path: child}},
		{{Name: " \t", Path: child}, {Name: "foreign-ancestor", Path: base}},
		{{Name: "foreign-ancestor", Path: base}, {Name: "bad", Path: child, GitCommonDir: "relative-invalid"}},
		{{Name: "", Path: base}, {Name: "foreign-child", Path: child}},
	} {
		got, ok, err := ResolveBinding(child, records)
		if err != nil || ok || got.Name != "" {
			t.Fatalf("skipped candidate widened binding: %+v %v %v", got, ok, err)
		}
	}
}

func TestCurrentIdentityActionableErrors(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, kind := range []string{"broken-marker", "dubious-ownership"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if kind == "broken-marker" {
				if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("broken"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				// Git's own ownership-test switch runs the real safe.directory refusal.
				t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
			}
			_, cause := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
			var exitErr *exec.ExitError
			if !errors.As(cause, &exitErr) {
				t.Fatalf("fixture did not refuse: %v", cause)
			}
			diagnostic := strings.TrimSpace(string(exitErr.Stderr))
			if kind == "dubious-ownership" && !strings.Contains(diagnostic, "detected dubious ownership") {
				t.Fatalf("not a safe.directory refusal: %s", diagnostic)
			}
			want := fmt.Sprintf("resolving workspace identity for directory %q: resolving repository identity: %v: %s; repair Git metadata or directory permissions; for dubious ownership, verify the owner and configure git safe.directory only for a trusted repository", dir, cause, diagnostic)
			_, _, err := ResolveBinding(dir, []Binding{{Name: "unrelated", Path: t.TempDir()}})
			if err == nil || err.Error() != want {
				t.Fatalf("exact identity error:\ngot: %v\nwant: %s", err, want)
			}
			t.Logf("%s: %s", kind, err)
		})
	}
}

func TestIdentityPermissionError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	original := gitCommonDirectory
	t.Cleanup(func() { gitCommonDirectory = original })
	cause := &os.PathError{Op: "fork/exec", Path: "git", Err: os.ErrPermission}
	gitCommonDirectory = func(string) ([]byte, error) { return nil, cause }
	_, _, err := ResolveBinding(dir, []Binding{{Name: "current", Path: dir}})
	want := fmt.Sprintf("resolving workspace identity for directory %q: resolving repository identity: %v; repair Git metadata or directory permissions; for dubious ownership, verify the owner and configure git safe.directory only for a trusted repository", dir, cause)
	if err == nil || err.Error() != want || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permission boot error: got=%v want=%s", err, want)
	}
	t.Log(err)
}

func TestBindingGitForkBudget(t *testing.T) {
	base := t.TempDir()
	main := filepath.Join(base, "main")
	linked := filepath.Join(base, "linked")
	detached := filepath.Join(base, "detached")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git("init", main)
	tree := git("-C", main, "hash-object", "-t", "tree", "-w", "--stdin")
	commit := git("-C", main, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit-tree", tree, "-m", "fixture")
	git("-C", main, "update-ref", "HEAD", commit)
	git("-C", main, "worktree", "add", "-b", "linked", linked)
	git("-C", main, "worktree", "add", "--detach", detached)
	canonical, common, err := DirectoryIdentity(main)
	if err != nil {
		t.Fatal(err)
	}
	original := gitCommonDirectory
	forks := 0
	gitCommonDirectory = func(path string) ([]byte, error) { forks++; return original(path) }
	t.Cleanup(func() { gitCommonDirectory = original })
	legacy := Binding{Name: "legacy", Path: canonical}
	for _, tc := range []struct {
		name, dir string
		records   []Binding
		want      int
	}{
		{"exact-path-no-legacy-probe", main, []Binding{legacy, {Name: "other", Path: linked}}, 1},
		{"stored-common-linked", linked, []Binding{{Name: "stored", Path: canonical, GitCommonDir: common}}, 1},
		{"stored-common-detached", detached, []Binding{{Name: "stored", Path: canonical, GitCommonDir: common}}, 1},
		{"cold-legacy", linked, []Binding{legacy}, 2},
		{"warm-legacy-detached", detached, []Binding{legacy}, 1},
		{"non-git", base, []Binding{{Name: "parent", Path: base}}, 0},
	} {
		forks = 0
		_, ok, err := ResolveBinding(tc.dir, tc.records)
		if err != nil || !ok || forks != tc.want {
			t.Fatalf("%s: found=%v forks=%d want=%d err=%v", tc.name, ok, forks, tc.want, err)
		}
		t.Logf("%s: total Git forks=%d", tc.name, forks)
	}
	// Failed legacy identities are memoized too, and a good repository match survives.
	broken := filepath.Join(base, "broken")
	if err := os.Mkdir(broken, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{2, 1} {
		forks = 0
		got, ok, err := ResolveBinding(linked, []Binding{{Name: "broken", Path: broken}, legacy})
		if err != nil || !ok || got.Name != "legacy" || forks != want {
			t.Fatalf("memoized error run%d: %+v %v forks=%d want=%d err=%v", i, got, ok, forks, want, err)
		}
		t.Logf("legacy-error run%d: total Git forks=%d", i, forks)
	}
	for _, records := range [][]Binding{
		{{Name: "", Path: canonical}, {Name: "foreign-parent", Path: base}},
		{{Name: "foreign-parent", Path: base}, {Name: " ", Path: canonical}},
	} {
		got, ok, err := ResolveBinding(linked, records)
		if err != nil || ok || got.Name != "" {
			t.Fatalf("skipped legacy worktree binding widened: %+v %v %v", got, ok, err)
		}
	}
	// Invalid common identity of the main checkout cannot select another repository.
	got, ok, err := ResolveBinding(linked, []Binding{{Name: "", Path: canonical, GitCommonDir: common}, {Name: "foreign-parent", Path: base}})
	if err != nil || ok || got.Name != "" {
		t.Fatalf("invalid repository binding widened: %+v %v %v", got, ok, err)
	}
}

func TestSaveRejectsRelativePathsWithoutWriting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	good := &Bindings{Bindings: []Binding{{Name: "good", Path: root}}}
	if err := Save(good); err != nil {
		t.Fatal(err)
	}
	path, err := FilePath()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range []Binding{
		{Name: "bad", Path: ""}, {Name: "bad", Path: "relative"},
		{Name: "bad", Path: root, GitCommonDir: "relative/.git"},
	} {
		if err := Save(&Bindings{Bindings: []Binding{binding}}); err == nil {
			t.Errorf("accepted nonabsolute binding: %+v", binding)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Errorf("invalid save changed file: %s; %v", after, err)
		}
	}
}

func TestResolveAmbiguousAncestorBindings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	leaf := filepath.Join(child, "leaf")
	if err := os.MkdirAll(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"one", "two"}, {"two", "one"}, {"same", "same"}} {
		bindings := []Binding{{Name: names[0], Path: parent}, {Name: names[1], Path: parent}}
		// The persisted slice permits duplicate paths; exercise that real input path.
		if err := Save(&Bindings{Bindings: bindings}); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{parent, child, leaf} {
			name, err := Resolve(dir)
			if names[0] == names[1] {
				if err != nil || name != "same" {
					t.Errorf("same name: %q, %v", name, err)
				}
			} else if err == nil || err.Error() != "ambiguous workspace binding for repository" {
				t.Errorf("conflicting names at %s resolved %q: %v", dir, name, err)
			}
		}
		// A closer, unambiguous ancestor still wins over more distant records.
		bindings = append(bindings, Binding{Name: "nearest", Path: child})
		for _, records := range [][]Binding{bindings, {bindings[2], bindings[1], bindings[0]}} {
			b, found, err := ResolveBinding(leaf, records)
			if err != nil || !found || b.Name != "nearest" {
				t.Errorf("nearest: %+v %v %v", b, found, err)
			}
		}
	}
}
