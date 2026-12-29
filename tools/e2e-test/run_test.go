package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newRunnerFixture(t *testing.T) string {
	t.Helper()
	copyRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	copyHostHarness(t, copyRoot)
	writeFixture(t, copyRoot, "test/e2e/internal/e2eutil/watchdog.go", `package e2eutil
const watchdogSentinelEnv = "FIXTURE_WATCHDOG"
func watchdogMain() {}
func startWatchdog() func() { return func() {} }
`)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "MAKE") || strings.HasPrefix(key, "GO_WEFT_CLI_") || strings.HasPrefix(key, "GIT_") || key == "MFLAGS" {
			t.Setenv(key, "")
		}
	}
	// Resolve caches before changing HOME or disabling the parent's Go config.
	for _, key := range []string{"GOMODCACHE", "GOCACHE"} {
		out, err := fixtureCommand(".", "go", "env", key)
		if err != nil {
			t.Fatalf("resolve parent %s: %v\n%s", key, err, out)
		}
		path := strings.TrimSpace(out)
		if !filepath.IsAbs(path) {
			t.Fatalf("parent %s is not an absolute cache path: %q", key, path)
		}
		t.Setenv(key, path)
	}
	t.Setenv("GOWORK", filepath.Join(copyRoot, "go.work"))
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOENV", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GONOPROXY", "none")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("HOME", t.TempDir())
	// A fixture make must not queue behind real checks for a host-wide CPU slot.
	t.Setenv("WEFT_CHECK_NO_CPU_LIMIT", "1")
	if out, err := fixtureCommand(copyRoot, "git", "init", "-q"); err != nil {
		t.Fatalf("initialize fixture Git root: %v\n%s", err, out)
	}
	return copyRoot
}

func writeFixture(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil { // #nosec G703 -- Names and temporary roots are owned by the fixture.
		t.Fatal(err)
	}
}

func TestMakeTestRunsNewE2ETest(t *testing.T) {
	root := newRunnerFixture(t)
	writeFixture(t, root, "cmd/weft/main.go", "package main\nfunc main() {}\n")
	for _, pkg := range []string{"test/e2e", "ordinary"} {
		writeFixture(t, root, pkg+"/fixture.go", "package fixture\n")
	}
	writeFixture(t, root, "internal/app/fixture.go", "package app\n")
	writeFixture(t, root, "internal/plugin/fixture.go", "package plugin\n")
	writeFixture(t, root, "test/e2e/existing_test.go", "package fixture\nimport \"testing\"\nfunc TestExisting(t *testing.T) {}\n")
	witnesses := t.TempDir()
	t.Setenv("NEW_TEST_WITNESSES", witnesses)
	addTest := func(path, witness, body string) {
		t.Helper()
		writeFixture(t, root, path, fmt.Sprintf(`package fixture
import ("os"; "path/filepath"; "testing")
func TestNewE2ETest(t *testing.T) {
 if err := os.WriteFile(filepath.Join(os.Getenv("NEW_TEST_WITNESSES"), %q), nil, 0600); err != nil { t.Fatal(err) }
 %s
}
`, witness, body))
	}
	addTest("test/e2e/new_test.go", "existing-package", "")
	addTest("test/e2e/newchild/new_test.go", "new-package", "")
	args := []string{"-o", "stage-bundled-binary", "test", "GO_TEST_TIMEOUT=2m", "SERIAL_TEST_TIMEOUT=2m", "VERSION=0.0.0-dev"}
	for range 2 {
		output, err := fixtureCommand(root, "make", args...)
		if err != nil {
			t.Fatalf("new tests did not pass through Make: %v\n%s", err, output)
		}
		for _, line := range strings.Split(output, "\n") {
			if strings.HasPrefix(line, "ok") && strings.Contains(line, "(cached)") {
				t.Fatalf("expected an uncached package result: %s", line)
			}
		}
		for _, file := range []string{"existing-package", "new-package"} {
			if err := os.Remove(filepath.Join(witnesses, file)); err != nil {
				t.Fatalf("no execution witness for %s: %v\n%s", file, err, output)
			}
		}
	}
	addTest("test/e2e/newchild/new_test.go", "new-package", `t.Fatal("new test assertion reached")`)
	output, err := fixtureCommand(root, "make", args...)
	if err == nil || !strings.Contains(output, "new test assertion reached") {
		t.Fatalf("Make did not propagate the new test failure: %v\n%s", err, output)
	}
}

func TestDecodeBatchesRejectsMissingSelection(t *testing.T) {
	for _, input := range []string{"", "{", `{"Dir":"/example"}`} {
		if _, err := decodeBatches(t.TempDir(), []byte(input)); err == nil {
			t.Errorf("accepted malformed selection %q", input)
		}
	}
}
