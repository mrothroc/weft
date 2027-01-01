package runtimepath

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuthorityRootRefusesUnisolatedTestHome(t *testing.T) {
	previous := authorityRootTesting
	authorityRootTesting = func() bool { return true }
	t.Cleanup(func() { authorityRootTesting = previous })
	// Model the operator HOME outside the test's temporary namespace without
	// ever pointing a writing probe at the actual operator HOME.
	home, temporary := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("TMPDIR", temporary)
	t.Setenv("TMP", temporary)
	t.Setenv("TEMP", temporary)
	t.Setenv(Env, temporary)
	_, err := AuthorityRoot()
	var required interface{ ErrorKind() string }
	if !errors.As(err, &required) || required.ErrorKind() != "adhoc_authority_test_isolation_required" {
		t.Errorf("unisolated test HOME did not refuse before authority writes: %v", err)
	}
	entries, readErr := os.ReadDir(home)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("unisolated test HOME was changed: %v %v", entries, readErr)
	}
}

func TestAuthorityRootUsesHomeOutsideTests(t *testing.T) {
	previous := authorityRootTesting
	authorityRootTesting = func() bool { return false }
	t.Cleanup(func() { authorityRootTesting = previous })
	home, temporary := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("TMPDIR", temporary)
	t.Setenv("TMP", temporary)
	t.Setenv("TEMP", temporary)
	root, err := AuthorityRoot()
	if err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if root != filepath.Join(physical, ".weft", "adhoc-authorities") {
		t.Fatalf("authority did not use configured HOME: %q", root)
	}
}

func TestAuthorityRootUsesPrivateTemporaryHome(t *testing.T) {
	temporary := t.TempDir()
	home := filepath.Join(temporary, "home")
	// t.TempDir may return a 0755 child of its private parent. HOME itself is
	// not the authority directory; that directory still requires 0700.
	if err := os.Mkdir(home, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("TMPDIR", temporary)
	t.Setenv("TMP", temporary)
	t.Setenv("TEMP", temporary)
	root, err := AuthorityRoot()
	if err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if root != filepath.Join(physical, ".weft", "adhoc-authorities") {
		t.Fatalf("authority escaped private HOME: %q", root)
	}
}

func TestAuthorityRootRefusesStateAliasOutsideTestHome(t *testing.T) {
	temporary, external := t.TempDir(), t.TempDir()
	home := filepath.Join(temporary, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(home, ".weft")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("TMPDIR", temporary)
	t.Setenv("TMP", temporary)
	t.Setenv("TEMP", temporary)
	_, err := AuthorityRoot()
	var required interface{ ErrorKind() string }
	if !errors.As(err, &required) || required.ErrorKind() != "adhoc_authority_test_isolation_required" {
		t.Errorf("authority state alias escaped test HOME: %v", err)
	}
	entries, readErr := os.ReadDir(external)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("authority state alias wrote outside HOME: %v %v", entries, readErr)
	}
}

func TestAdhocAuthorityRootModeRefusalNamesAuthorityEnv(t *testing.T) {
	root := filepath.Join(t.TempDir(), "authority")
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(AuthorityEnv, root)
	_, err := AuthorityRoot()
	if err == nil {
		t.Fatal("accepted authority root at mode 0755")
	}
	if !strings.Contains(err.Error(), AuthorityEnv) {
		t.Fatalf("authority refusal does not name %s: %v", AuthorityEnv, err)
	}
	if strings.Contains(err.Error(), Env) {
		t.Fatalf("authority refusal names %s instead of %s: %v", Env, AuthorityEnv, err)
	}
}

func TestRuntimeDirModeRefusalStillNamesRuntimeEnv(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	_, err := Resolve(root, "")
	if err == nil {
		t.Fatal("accepted runtime root at mode 0755")
	}
	if !strings.Contains(err.Error(), Env) {
		t.Fatalf("runtime refusal does not name %s: %v", Env, err)
	}
}

func TestAdhocReferenceAuthorityRootExplicit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "independent-authority")
	t.Setenv("WEFT_ADHOC_AUTHORITY_ROOT", root)
	actual, err := AuthorityRoot()
	if err != nil {
		t.Fatal(err)
	}
	expected, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal("explicit authority was not created:", err)
	}
	if actual != expected {
		t.Fatalf("explicit authority ignored: got %s want %s", actual, expected)
	}
}
