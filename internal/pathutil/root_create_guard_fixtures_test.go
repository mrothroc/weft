package pathutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootCreateGuardFixtures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		source string
		want   string
	}{
		{"cohort-raw", "internal/daemon/maintenance/cohort_lock_unix.go", `package fixture
import "os"
func lockCohortFile(root *os.Root, name string) {
 _, _ = root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
}`, "raw non-exclusive"},
		{"lifecycle-raw", "internal/daemon/dispatch/admissionstore/lifecycle_lock.go", `package fixture
import "os"
func WithOccurrenceEffectLock(root *os.Root, stripe string) {
 _, _ = root.OpenFile("dispatch-lifecycle-"+stripe+".lock", os.O_CREATE|os.O_RDWR, 0600)
}`, "raw non-exclusive"},
		{"provider-raw", "internal/daemon/dispatch/admissionstore/provider_lock.go", `package fixture
import "os"
func lockRecord(root *os.Root, prefix, digest string) {
 _, _ = root.OpenFile(prefix+digest+".lock", os.O_CREATE|os.O_RDWR, 0600)
}`, "raw non-exclusive"},
		{"new-directory-and-name", "new/production/another.go", `package fixture
import "os"
func futureLock(root *os.Root) { _, _ = root.OpenFile("different-name", os.O_RDWR|os.O_CREATE, 0600) }`, "raw non-exclusive"},
		{"alias-and-parentheses", "core/lock.go", `package fixture
import fs "os"
func f(root *fs.Root) { _, _ = root.OpenFile("lock", (fs.O_RDWR | (fs.O_CREATE)), 0600) }`, "raw non-exclusive"},
		{"flags-variable", "flags.go", `package fixture
import "os"
func f(root *os.Root) { flags := os.O_RDWR; flags |= os.O_CREATE; _, _ = root.OpenFile("lock", flags, 0600) }`, "raw non-exclusive"},
		{"conditional-exclusive-flags", "flags.go", `package fixture
import "os"
func f(root *os.Root, create bool) {
 flags := os.O_RDWR
 if create { flags |= os.O_CREATE | os.O_EXCL }
 _, _ = root.OpenFile("lock", flags, 0600)
}`, ""},
		{"conditional-unsafe-branch", "flags.go", `package fixture
import "os"
func f(root *os.Root, create bool) {
 flags := os.O_CREATE|os.O_RDWR
 if create { flags = os.O_RDWR|os.O_CREATE|os.O_EXCL }
 _, _ = root.OpenFile("lock", flags, 0600)
}`, "raw non-exclusive"},
		{"constant-alias", "constants.go", `package fixture
import "os"
const create = os.O_CREATE
func f(root *os.Root) { _, _ = root.OpenFile("lock", os.O_RDWR|create, 0600) }`, "raw non-exclusive"},
		{"exclusive-control", "safe.go", `package fixture
import "os"
func f(root *os.Root) { _, _ = root.OpenFile("lock", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600) }`, ""},
		{"existing-control", "sdlc-contract/safe.go", `package fixture
import fs "os"
func f(root *fs.Root) { _, _ = root.OpenFile("lock", fs.O_RDWR, 0600) }`, ""},
		{"plain-os-control", "plain.go", `package fixture
import fs "os"
func f() { _, _ = fs.OpenFile("lock", fs.O_RDWR|fs.O_CREATE, 0600); _, _ = fs.Create("other") }`, ""},
		{"unknown-expression", "unknown.go", `package fixture
import "os"
func f(root *os.Root, flags int) { _, _ = root.OpenFile("lock", flags, 0600) }`, "unsupported"},
		{"unknown-function", "unknown.go", `package fixture
import "os"
func flags() int { return os.O_CREATE }
func f(root *os.Root) { _, _ = root.OpenFile("lock", flags(), 0600) }`, "unsupported"},
		{"root-create-parameter", "create.go", `package fixture
import fs "os"
func f(root *fs.Root) { _, _ = root.Create("lock") }`, "Root.Create"},
		{"root-create-openroot", "create.go", `package fixture
import fs "os"
func f() { root, _ := fs.OpenRoot("dir"); _, _ = root.Create("lock") }`, "Root.Create"},
		{"root-create-field", "create.go", `package fixture
import "os"
type checked struct { Confined *os.Root }
func f(c checked) { _, _ = c.Confined.Create("lock") }`, "Root.Create"},
		{"method-expression", "method.go", `package fixture
import "os"
func f(root *os.Root) { _, _ = (*os.Root).OpenFile(root, "lock", os.O_CREATE|os.O_RDWR, 0600) }`, "raw non-exclusive"},
		{"other-create-control", "other.go", `package fixture
type service interface { Create(string) }
func f(s service) { s.Create("task") }`, ""},
		{"other-platform-raw", "lock_windows.go", `//go:build windows
package fixture
import "os"
func f(root *os.Root) { _, _ = root.OpenFile("lock", os.O_CREATE|os.O_RDWR, 0600) }`, "raw non-exclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := rootCreateFixture(t, map[string]string{tc.path: tc.source})
			findings, files, err := scanRootCreates(root, nil)
			if err != nil || files != 1 {
				t.Fatalf("fixture scan: files=%d err=%v", files, err)
			}
			if tc.want == "" {
				if len(findings) != 0 {
					t.Fatalf("valid control refused: %v", findings)
				}
				return
			}
			if len(findings) != 1 || findings[0].file != tc.path || findings[0].line < 1 || !strings.Contains(findings[0].reason, tc.want) {
				t.Fatalf("expected one %q file:line finding in %s, got %v", tc.want, tc.path, findings)
			}
			anchor := ".OpenFile("
			if tc.want == "Root.Create" {
				anchor = ".Create("
			}
			at := strings.Index(tc.source, anchor)
			if at < 0 {
				t.Fatalf("fixture lacks diagnostic anchor %s", anchor)
			}
			if wantLine := strings.Count(tc.source[:at], "\n") + 1; findings[0].line != wantLine {
				t.Fatalf("diagnostic line=%d, want %d: %v", findings[0].line, wantLine, findings)
			}
			t.Log(findings[0].String())
		})
	}
}

func TestRootCreateGuardOwnerFixtures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		want   string
	}{
		{"shared-helper", `package fixture
import "os"
import confined "wefthq.dev/weft/internal/pathutil"
func lock(root *os.Root) { _, _ = confined.OpenOrCreateRootFile(root, "lock", os.O_RDWR, 0600) }`, ""},
		{"absolute-path-bypass", `package fixture
import "os"
func lock() { _, _ = os.OpenFile("/absolute/lock", os.O_CREATE|os.O_RDWR, 0600) }`, "must call pathutil.OpenOrCreateRootFile"},
		{"wrong-import", `package fixture
import "os"
import confined "example.invalid/other"
func lock(root *os.Root) { _, _ = confined.OpenOrCreateRootFile(root, "lock", os.O_RDWR, 0600) }`, "must call pathutil.OpenOrCreateRootFile"},
		{"missing-function", "package fixture\nfunc unrelated() {}", "missing lock owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := rootCreateFixture(t, map[string]string{"lock.go": tc.source})
			findings, _, err := scanRootCreates(root, map[string]string{"lock.go": "lock"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && len(findings) != 0 {
				t.Fatalf("safe helper control refused: %v", findings)
			}
			if tc.want != "" && (len(findings) != 1 || !strings.Contains(findings[0].reason, tc.want)) {
				t.Fatalf("expected %q, got %v", tc.want, findings)
			}
		})
	}
}

func TestRootCreateGuardExclusions(t *testing.T) {
	files := map[string]string{"shipped.go": "package fixture\n"}
	for _, path := range []string{"probe_test.go", "nested/testdata/probe.go", "test/e2e/internal/probe.go", "internal/testutil/probe.go", ".lane/probe.go"} {
		files[path] = "intentionally invalid Go: excluded fixture"
	}
	root := rootCreateFixture(t, files)
	findings, count, err := scanRootCreates(root, nil)
	if err != nil || count != 1 || len(findings) != 0 {
		t.Fatalf("exclusion boundary: findings=%v files=%d err=%v", findings, count, err)
	}
}

func TestRootCreateGuardCannotEvaluate(t *testing.T) {
	for _, name := range []string{"missing-module", "parse-error", "empty-corpus"} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{}
			if name == "parse-error" {
				files["invalid.go"] = "not Go"
			}
			root := rootCreateFixture(t, files)
			if name == "missing-module" {
				if err := os.Remove(filepath.Join(root, "core/go.mod")); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := scanRootCreates(root, nil); err == nil {
				t.Fatal("unavailable scan evidence silently approved")
			}
		})
	}
}

func rootCreateFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{
		"go.mod": "module fixture.invalid/host\n", "core/go.mod": "module fixture.invalid/core\n", "sdlc-contract/go.mod": "module fixture.invalid/contract\n",
	}
	for path, source := range files {
		all[path] = source
	}
	for path, source := range all {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
