package pluginserver

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// writeTrustScript writes an executable script under dir and returns its path.
func writeTrustScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestScriptRunnerRejectsUntrustedComponents proves the gate refuses a
// gate-script tree a non-owner could swap: symlinked components (even when the
// link target stays inside the root), group- or world-writable components, and
// components owned by another uid.
func TestScriptRunnerRejectsUntrustedComponents(t *testing.T) {
	const script = "#!/bin/sh\nexit 0\n"
	setup := func(t *testing.T) (root, nested string) {
		t.Helper()
		root = t.TempDir()
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		nested = filepath.Join(root, "nested")
		if err := os.Mkdir(nested, 0700); err != nil {
			t.Fatal(err)
		}
		return root, nested
	}

	t.Run("symlinked-script-inside-root", func(t *testing.T) {
		root, nested := setup(t)
		writeTrustScript(t, nested, "gate.sh", script)
		if err := os.Symlink(filepath.Join(nested, "gate.sh"), filepath.Join(nested, "alias.sh")); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(nested, "alias.sh")); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlinked script accepted: %v", err)
		}
	})

	t.Run("symlinked-intermediate-inside-root", func(t *testing.T) {
		root, _ := setup(t)
		real := filepath.Join(root, "real")
		if err := os.Mkdir(real, 0700); err != nil {
			t.Fatal(err)
		}
		writeTrustScript(t, real, "gate.sh", script)
		if err := os.Symlink(real, filepath.Join(root, "alias")); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(root, "alias", "gate.sh")); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlinked intermediate accepted: %v", err)
		}
	})

	t.Run("group-writable-directory", func(t *testing.T) {
		root, nested := setup(t)
		if err := os.Chmod(nested, 0770); err != nil {
			t.Fatal(err)
		}
		writeTrustScript(t, nested, "gate.sh", script)
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(nested, "gate.sh")); err == nil || !strings.Contains(err.Error(), "group- or world-writable") || !strings.Contains(err.Error(), "chmod go-w") {
			t.Fatalf("group-writable directory accepted: %v", err)
		}
	})

	t.Run("world-writable-directory", func(t *testing.T) {
		root, nested := setup(t)
		if err := os.Chmod(nested, 0707); err != nil {
			t.Fatal(err)
		}
		writeTrustScript(t, nested, "gate.sh", script)
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(nested, "gate.sh")); err == nil || !strings.Contains(err.Error(), "group- or world-writable") || !strings.Contains(err.Error(), "chmod go-w") {
			t.Fatalf("world-writable directory accepted: %v", err)
		}
	})

	t.Run("group-writable-script", func(t *testing.T) {
		root, nested := setup(t)
		scriptPath := writeTrustScript(t, nested, "gate.sh", script)
		if err := os.Chmod(scriptPath, 0770); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(nested, "gate.sh")); err == nil || !strings.Contains(err.Error(), "group- or world-writable") || !strings.Contains(err.Error(), "chmod go-w") {
			t.Fatalf("group-writable script accepted: %v", err)
		}
	})

	t.Run("group-writable-root", func(t *testing.T) {
		root, nested := setup(t)
		if err := os.Chmod(root, 0770); err != nil {
			t.Fatal(err)
		}
		writeTrustScript(t, nested, "gate.sh", script)
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(nested, "gate.sh")); err == nil || !strings.Contains(err.Error(), "group- or world-writable") {
			t.Fatalf("group-writable root accepted: %v", err)
		}
	})

	t.Run("foreign-owned-component", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("an unprivileged test cannot create a foreign-owned component; the predicate table test covers the logic")
		}
		root, nested := setup(t)
		writeTrustScript(t, nested, "gate.sh", script)
		if err := os.Chown(nested, 65534, -1); err != nil {
			t.Fatalf("chown: %v", err)
		}
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(nested, "gate.sh")); err == nil || !strings.Contains(err.Error(), "owned by uid 65534") || !strings.Contains(err.Error(), "chown") {
			t.Fatalf("foreign-owned component accepted: %v", err)
		}
	})

	t.Run("check-refuses-untrusted-tree", func(t *testing.T) {
		root, nested := setup(t)
		if err := os.Chmod(nested, 0770); err != nil {
			t.Fatal(err)
		}
		writeTrustScript(t, nested, "gate.sh", script)
		t.Setenv(gateScriptRootEnv, root)
		g := &scriptRunnerGate{}
		if _, err := g.Check(context.Background(), gate.StageOutput{Data: scriptRunnerInput{ScriptPath: filepath.Join(nested, "gate.sh")}}); err == nil {
			t.Fatal("gate Check accepted an untrusted tree")
		}
	})
}

// TestScriptRunnerAcceptsTrustedTree is the control: a plain in-root script in
// owner-owned, non-writable directories still runs and reports findings, for a
// relative path, an absolute path, and a root reached through a symlink.
func TestScriptRunnerAcceptsTrustedTree(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "checks")
	if err := os.Mkdir(nested, 0755); err != nil {
		t.Fatal(err)
	}
	writeTrustScript(t, nested, "gate.sh", "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"missing_purpose\",\"severity\":\"HIGH\",\"description\":\"control\"}'\n")

	t.Run("relative-path", func(t *testing.T) {
		t.Setenv(gateScriptRootEnv, root)
		got, err := validateScriptPath(filepath.Join("checks", "gate.sh"))
		if err != nil {
			t.Fatal(err)
		}
		resolvedRoot, err := resolveDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(resolvedRoot, "checks", "gate.sh"); got != want {
			t.Fatalf("path = %q, want %q", got, want)
		}
	})

	t.Run("absolute-path", func(t *testing.T) {
		t.Setenv(gateScriptRootEnv, root)
		if _, err := validateScriptPath(filepath.Join(root, "checks", "gate.sh")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("symlinked-root", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "root-link")
		if err := os.Symlink(root, link); err != nil {
			t.Fatal(err)
		}
		t.Setenv(gateScriptRootEnv, link)
		if _, err := validateScriptPath(filepath.Join("checks", "gate.sh")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("reports-findings", func(t *testing.T) {
		t.Setenv(gateScriptRootEnv, root)
		g := &scriptRunnerGate{}
		result, err := g.Check(context.Background(), gate.StageOutput{Data: scriptRunnerInput{ScriptPath: filepath.Join("checks", "gate.sh")}})
		if err != nil || result.Passed || len(result.Violations) != 1 || result.Violations[0].Type != "missing_purpose" {
			t.Fatalf("unexpected result: %+v %v", result, err)
		}
	})
}

// scriptFakeInfo is a synthetic fs.FileInfo for the pure predicate test, so the
// decision logic is covered without needing to create a foreign-owned file.
type scriptFakeInfo struct {
	name string
	mode fs.FileMode
	uid  int
	sys  any
}

func (f scriptFakeInfo) Name() string       { return f.name }
func (f scriptFakeInfo) Size() int64        { return 0 }
func (f scriptFakeInfo) Mode() fs.FileMode  { return f.mode }
func (f scriptFakeInfo) ModTime() time.Time { return time.Time{} }
func (f scriptFakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f scriptFakeInfo) Sys() any {
	if f.sys != nil {
		return f.sys
	}
	return fakeOwnerSys(f.uid)
}

func TestScriptComponentTrustPredicate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ownership evidence is unavailable on this platform; the gate fails closed")
	}
	euid := os.Geteuid()
	foreign := 4242
	if foreign == euid {
		foreign++
	}
	cases := []struct {
		name   string
		info   fs.FileInfo
		rel    string
		isRoot bool
		final  bool
		want   string
	}{
		{"trusted-final", scriptFakeInfo{mode: 0o755, uid: euid}, "gate.sh", false, true, ""},
		{"trusted-dir", scriptFakeInfo{mode: fs.ModeDir | 0o755, uid: euid}, "nested", false, false, ""},
		{"root-owned-dir", scriptFakeInfo{mode: fs.ModeDir | 0o755, uid: 0}, "nested", false, false, ""},
		{"trusted-root", scriptFakeInfo{mode: fs.ModeDir | 0o700, uid: euid}, ".", true, false, ""},
		{"symlink-is-refused-even-in-root", scriptFakeInfo{mode: fs.ModeSymlink | 0o777, uid: euid}, "alias", false, true, "symlink"},
		{"symlink-root-skips-link-check", scriptFakeInfo{mode: fs.ModeDir | 0o700, uid: euid}, ".", true, false, ""},
		{"group-writable", scriptFakeInfo{mode: fs.ModeDir | 0o770, uid: euid}, "nested", false, false, "group- or world-writable"},
		{"world-writable-final", scriptFakeInfo{mode: 0o702, uid: euid}, "gate.sh", false, true, "group- or world-writable"},
		{"foreign-owned", scriptFakeInfo{mode: fs.ModeDir | 0o755, uid: foreign}, "nested", false, false, "owned by uid"},
		{"intermediate-not-directory", scriptFakeInfo{mode: 0o644, uid: euid}, "nested", false, false, "not a directory"},
		{"final-not-regular", scriptFakeInfo{mode: fs.ModeDir | 0o755, uid: euid}, "nested", false, true, "regular file"},
		{"no-ownership-evidence", scriptFakeInfo{mode: fs.ModeDir | 0o755, sys: struct{}{}}, "nested", false, false, "ownership"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := scriptComponentTrust(tc.info, tc.rel, tc.isRoot, tc.final)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("trusted component refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("untrusted component accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal %q does not name %q", err, tc.want)
			}
		})
	}
}
