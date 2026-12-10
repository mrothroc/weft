package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/e2ehost"
)

func TestHostEnvironmentIsScoped(t *testing.T) {
	t.Setenv(e2ehost.Env, "stale-parent-manifest")
	root := t.TempDir()
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{filepath.Join(root, "test", "e2e"), true},
		{filepath.Join(root, "test", "e2e", "cli"), true},
		{filepath.Join(root, "test", "e2e-other"), false},
		{filepath.Join(root, "internal", "app"), false},
		{"", false},
	} {
		if got := isE2EPackage(root, tc.dir); got != tc.want {
			t.Fatalf("package %q: %t, want %t", tc.dir, got, tc.want)
		}
		joined := strings.Join(packageEnv("current-manifest", tc.want), "\n")
		if strings.Contains(joined, "stale-parent-manifest") || strings.Contains(joined, e2ehost.Env+"=current-manifest") != tc.want {
			t.Fatalf("manifest escaped package scope: %s", joined)
		}
	}
	if strings.Contains(strings.Join(packageEnv("", true), "\n"), e2ehost.Env+"=") {
		t.Fatal("disabled sharing inherited a stale manifest")
	}
}

func TestBuildTestHostCommand(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module wefthq.dev/weft\n\ngo 1.24\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "cmd", "weft")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "fixture")
	if err := dispatch([]string{"build-test-host", "-root", root, "-output", output}); err != nil {
		t.Fatal(err)
	}
	if err := e2ehost.VerifyBinary(output); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, "Makefile", "build:\n\tgo build -o weft ./cmd/weft\n")
	if err := dispatch([]string{"build-test-host", "-root", root, "-development-make"}); err != nil {
		t.Fatal(err)
	}
	if err := e2ehost.VerifyBinary(filepath.Join(root, "weft")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"build-test-host", "-root", root},
		{"build-test-host", "-root", root, "-output", output, "-development-make"},
	} {
		if err := dispatch(args); err == nil {
			t.Fatalf("accepted invalid build modes: %v", args)
		}
	}
}

// Use the real TestMain implementation in a tiny temp module. Only the watchdog
// is stubbed: these fixture tests never spawn daemons. This checks ownership and
// fallback in the disposable checkout.
func TestSharedHostLifetimeAndPackageIsolation(t *testing.T) {
	root := newRunnerFixture(t)
	write := func(name, body string) { writeFixture(t, root, name, body) }
	write("cmd/weft/main.go", "package main\nimport \"fmt\"\nfunc main() { fmt.Print(\"fixture host\") }\n")
	records := t.TempDir()
	t.Setenv("HOST_TEST_RECORDS", records)
	t.Setenv(e2ehost.Env, filepath.Join(root, "stale.json"))
	for _, name := range []string{"first", "second"} {
		write("test/e2e/"+name+"/main_test.go", `package fixture
import (
 "encoding/json"
 "os"
 "os/exec"
 "path/filepath"
 "testing"
 "wefthq.dev/weft/test/e2e/internal/e2eutil"
)
func TestMain(m *testing.M) { e2eutil.RunTests(m) }
func TestHost(t *testing.T) {
 if len(os.Getenv("GO_WEFT_TEST_WORKER_SCOPE")) != 32 {
  t.Fatal("missing independent worker scope")
 }
 out, err := exec.Command(e2eutil.BinaryPath).CombinedOutput()
 if err != nil || string(out) != "fixture host" { t.Fatalf("host: %v %s", err, out) }
 cache := filepath.Join(e2eutil.BundledCacheDir, "owned")
 if err := os.WriteFile(cache, []byte("private"), 0600); err != nil { t.Fatal(err) }
 wd, err := os.Getwd(); if err != nil { t.Fatal(err) }
 data, err := json.Marshal([]string{e2eutil.BinaryPath, e2eutil.BundledCacheDir})
 if err != nil { t.Fatal(err) }
 if err := os.WriteFile(filepath.Join(os.Getenv("HOST_TEST_RECORDS"), filepath.Base(wd)), data, 0600); err != nil { t.Fatal(err) }
 if filepath.Base(wd) == "first" { t.Fatal("planted package failure") }
}
`)
	}
	write("internal/app/control_test.go", `package app
import ("os"; "testing")
func TestApp(t *testing.T) {
 if _, present := os.LookupEnv("WEFT_E2E_HOST_MANIFEST"); present { t.Fatal("manifest reached app") }
 if err := os.WriteFile(os.Getenv("HOST_TEST_RECORDS")+"/app", nil, 0600); err != nil { t.Fatal(err) }
 t.Fatal("planted first batch failure")
}
func TestSelected(t *testing.T) {
 if err := os.WriteFile(os.Getenv("HOST_TEST_RECORDS")+"/selected", nil, 0600); err != nil { t.Fatal(err) }
}
`)
	profile := filepath.Join(root, "coverage.out")
	out, err := fixtureCommand(root, "go", "run", "./tools/e2e-test", "run", "-timeout=2m", "-v", "-race",
		"-coverprofile="+profile, "./internal/app", "./test/e2e/first", "./test/e2e/second")
	if err == nil || !strings.Contains(out, "planted first batch failure") ||
		!strings.Contains(out, "planted package failure") || strings.Contains(out, "[setup failed]") {
		t.Fatalf("fixture did not reach both planted failures: %v\n%s", err, out)
	}
	if strings.Count(out, "BUILD shared E2E host: tagged Go build") != 1 {
		t.Fatalf("expected one shared build:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(records, "app")); err != nil {
		t.Fatal(err)
	}

	coverage, readErr := os.ReadFile(profile)
	if readErr != nil || !strings.HasPrefix(string(coverage), "mode: atomic\n") || strings.Count(string(coverage), "mode: ") != 1 {
		t.Fatalf("race coverage lost after package failure: %v\n%s", readErr, coverage)
	}
	read := func(name string) []string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(records, name))
		if err != nil {
			t.Fatal(err)
		}
		var record []string
		if err := json.Unmarshal(b, &record); err != nil {
			t.Fatal(err)
		}
		return record
	}
	a, b := read("first"), read("second")
	if a[0] != b[0] || a[1] == b[1] {
		t.Fatalf("host not shared or caches not isolated: %v %v", a, b)
	}
	for _, path := range []string{a[0], a[1], b[1]} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("owned artifact not cleaned: %s: %v", path, err)
		}
	}
	// No manifest: direct go test still builds and cleans a private host.
	t.Setenv(e2ehost.Env, "")
	if out, err := fixtureCommand(root, "go", "test", "-count=1", "./test/e2e/second"); err != nil {
		t.Fatalf("direct fallback: %v\n%s", err, out)
	}
	c := read("second")
	if c[0] == a[0] {
		t.Fatal("direct run reused expired shared host")
	}
	if _, err := os.Stat(c[0]); !os.IsNotExist(err) {
		t.Fatalf("fallback host not cleaned: %v", err)
	}
	// A broken explicit handoff must fail closed; listing must still skip host
	// acquisition entirely. Remove the build source to expose an accidental fallback.
	if err := os.RemoveAll(filepath.Join(root, "cmd")); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "missing-host.json")
	t.Setenv(e2ehost.Env, missing)
	if out, err := fixtureCommand(root, "go", "test", "-list", ".", "./test/e2e/second"); err != nil {
		t.Fatalf("listing acquired a host: %v\n%s", err, out)
	}
	out, err = fixtureCommand(root, "go", "test", "-count=1", "./test/e2e/second")
	if err == nil || !strings.Contains(out, "failed to acquire E2E host") || strings.Contains(out, "build E2E host") {
		t.Fatalf("invalid manifest did not refuse without fallback: %v\n%s", err, out)
	}
	// Excluding both e2e packages must avoid a shared build even though the
	// selection initially contains them and the host source has been removed.
	if err := os.Remove(filepath.Join(records, "selected")); err != nil {
		t.Fatal(err)
	}
	out, err = fixtureCommand(root, "go", "run", "./tools/e2e-test", "run", "-timeout=2m", "-skip", "^TestApp$",
		"-exclude-package", "wefthq.dev/weft/test/e2e/first", "-exclude-package", "wefthq.dev/weft/test/e2e/second",
		"./internal/app", "./test/e2e/first", "./test/e2e/second")
	if err != nil || strings.Contains(out, "BUILD shared E2E host") {
		t.Fatalf("expected only the unskipped app test to run: %v\n%s", err, out)
	}
	if err := os.Remove(filepath.Join(records, "selected")); err != nil {
		t.Fatal(err)
	}
	out, err = fixtureCommand(root, "go", "run", "./tools/e2e-test", "run", "-timeout=2m", "-run", "^TestSelected$", "./internal/app")
	if err != nil {
		t.Fatalf("runner ignored -run: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(records, "selected")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, want string
	}{
		{"outside selection", "wefthq.dev/weft/test/e2e/first", `excluded package "wefthq.dev/weft/test/e2e/first" is not in the resolved selection`},
		{"all excluded", "wefthq.dev/weft/internal/app", "no selected Go packages remain after exclusions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := fixtureCommand(root, "go", "run", "./tools/e2e-test", "run", "-timeout=2m",
				"-exclude-package", tc.path, "./internal/app")
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("expected exclusion refusal %q: %v\n%s", tc.want, err, out)
			}
		})
	}
	write("internal/app/timeout_test.go", `package app
import "testing"
func TestStall(t *testing.T) { <-make(chan struct{}) }
`)
	out, err = fixtureCommand(root, "go", "run", "./tools/e2e-test", "run", "-timeout=100ms", "-run", "^TestStall$", "./internal/app")
	if err == nil || !strings.Contains(out, "test timed out after 100ms") || !strings.Contains(out, "TestStall") {
		t.Fatalf("runner did not enforce the Go package timeout: %v\n%s", err, out)
	}
}

func fixtureCommand(root, program string, args ...string) (string, error) {
	cmd := exec.Command(program, args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return string(out), err
}
