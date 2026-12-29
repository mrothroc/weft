package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The gate's Go test invocations must never accept a cached pass. The cache
// keys a package's result on the files its test process opened, so a test that
// reads a changed file through a subprocess (a `go test -c` build of another
// package, for example) replays its old pass on a tree where it fails. That
// was measured for the root module (internal/cli/processtest) and for core
// (core/routing reading a weft-local schema). Uncached runs cost no more
// wall time than cached ones on the gate host, so every invocation opts out.
//
// Each case names a goal and the recipe line that runs its tests. The Makefile
// is dry-run (make -n) from a temporary copy, so nothing executes and the
// checkout is never written.
func TestGateTestInvocationsAreUncached(t *testing.T) {
	for _, tc := range []struct {
		goal, invocation string
	}{
		{"test", "cli-test-build-context -- test "},
		// The command itself, not the recipe's "==> go test" banner.
		{"check-modules", "&& go test "},
	} {
		t.Run(tc.goal, func(t *testing.T) {
			lines := makeDryRunLines(t, tc.goal, tc.invocation)
			for _, line := range lines {
				if !strings.Contains(line, " -count=1") {
					t.Errorf("make %s runs a cacheable test invocation (no -count=1):\n%s", tc.goal, line)
				}
			}
		})
	}
	for _, goal := range []string{"test", "test-v", "test-race", "test-cover", "test-e2e", "check-shard-root-test"} {
		t.Run(goal+"/serial", func(t *testing.T) {
			lines := makeDryRunLines(t, goal, "go run ./tools/e2e-test run ",
				"SERIAL_TEST_TIMEOUT=4m", "GO_TEST_TIMEOUT=3m", "CHECK_SHARD_SERIAL=./test/e2e/cli")
			for _, line := range lines {
				for _, want := range []string{`-timeout="4m"`, "-count=1", "-p=1", "-parallel=1"} {
					if !strings.Contains(line, want) {
						t.Errorf("make %s lacks %s in %s", goal, want, line)
					}
				}
			}
		})
	}
}

// Drive the real recipes with two tiny packages. The command overrides bypass
// the production runners while keeping package selection and coverage in Make.
func TestMakeTestRunsBothLegs(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, failLeg    string
		exitCode         int
		parallel, serial string
		failedProfile    string
	}{
		{"parallel-fails", "Parallel", 2, "FAIL", "PASS", ""},
		{"all-green", "", 0, "PASS", "PASS", ""},
		{"serialized-fails", "Serialized", 2, "PASS", "FAIL", ""},
		{"parallel-profile-missing", "Parallel", 2, "FAIL", "PASS", "missing"},
		{"serialized-profile-missing", "Serialized", 2, "PASS", "FAIL", "missing"},
		{"parallel-profile-partial", "Parallel", 2, "FAIL", "PASS", "partial"},
	}
	for _, goal := range []string{"test", "test-v", "check-shard-root-test", "test-cover"} {
		for _, tc := range cases {
			if tc.failedProfile != "" && goal != "test-cover" {
				continue
			}
			t.Run(goal+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				writeMakeTestFixture(t, dir, data)
				cmd := exec.Command("make", "-k", goal, "VERSION=0.0.0-dev",
					"TIMING_SENSITIVE_PKGS=./serialized", "TIMING_SENSITIVE_PKG_RE=/serialized",
					"CHECK_SHARD_PARALLEL=./parallel", "CHECK_SHARD_SERIAL=./serialized",
					"test_parallel_command=sh fixture-test $(1) $(2)",
					"test_serial_command=sh fixture-test -count=1 -p=1 -parallel=1 $(1) $(2)")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "MAKEFLAGS=", "MFLAGS=", "MAKEFILES=", "GOWORK=off",
					"GOENV=off", "GOFLAGS=", "FAIL_LEG="+tc.failLeg, "FAILED_PROFILE="+tc.failedProfile)
				out, err := cmd.CombinedOutput()
				if cmd.ProcessState == nil {
					t.Fatalf("start make: %v", err)
				}
				t.Logf("make -k %s exit %d\n%s", goal, cmd.ProcessState.ExitCode(), out)
				if got := cmd.ProcessState.ExitCode(); got != tc.exitCode {
					t.Errorf("make exit = %d, want %d", got, tc.exitCode)
				}
				if tc.failLeg != "" && !strings.Contains(string(out), "Error 9") {
					t.Error("make did not report the planted runner exit status 9")
				}
				if !strings.Contains(string(out), "--- "+tc.parallel+": TestParallelFixture (") {
					t.Errorf("parallel package did not report %s", tc.parallel)
				}
				if !strings.Contains(string(out), "--- "+tc.serial+": TestSerializedFixture (") {
					t.Errorf("serialized package did not report %s", tc.serial)
				}
				if goal == "test-cover" {
					checkMakeTestCoverage(t, dir, tc.failLeg, tc.failedProfile)
				}
			})
		}
	}
}

func writeMakeTestFixture(t *testing.T, dir string, data []byte) {
	t.Helper()
	toolchainWrite(t, filepath.Join(dir, "Makefile"), string(data))
	toolchainWrite(t, filepath.Join(dir, "tools/check-cpu-budget/run"), `set -eu
test -n "$WEFT_PACKAGE_TIMING_OUT"
echo "limiter $1 $2 $3"
exec "$@"
`)
	toolchainWrite(t, filepath.Join(dir, "go.mod"), "module example.test/fixture\n\ngo 1.27.0\n")
	toolchainWrite(t, filepath.Join(dir, "internal/scripts/check-build-toolchain"), "#!/bin/sh\nexit 0\n")
	toolchainWrite(t, filepath.Join(dir, "internal/scripts/development-go-build"), "exit 0\n")
	// Go normally writes coverage records for a failing test. Simulate the
	// missing or truncated profile that an earlier command failure can leave.
	toolchainWrite(t, filepath.Join(dir, "fixture-test"), `#!/bin/sh
set -e
if go test -v "$@"; then exit 0; fi
for arg do
	case "$arg" in
		-coverprofile=*)
			profile=${arg#-coverprofile=}
			case "$FAILED_PROFILE" in
				missing) rm "$profile" ;;
				partial) printf 'incomplete coverage record' >> "$profile" ;;
			esac
			;;
	esac
done
exit 9
`)
	for _, leg := range []string{"Parallel", "Serialized"} {
		toolchainWrite(t, filepath.Join(dir, strings.ToLower(leg), "fixture.go"),
			"package fixture\n\nfunc covered() bool { return true }\n")
		toolchainWrite(t, filepath.Join(dir, strings.ToLower(leg), "fixture_test.go"), `package fixture

import (
	"os"
	"testing"
)

func Test`+leg+`Fixture(t *testing.T) {
	if !covered() || os.Getenv("FAIL_LEG") == "`+leg+`" {
		t.Fatal("planted package failure")
	}
}
`)
	}
}

func checkMakeTestCoverage(t *testing.T, dir, failLeg, failedProfile string) {
	t.Helper()
	profile, err := os.ReadFile(filepath.Join(dir, "coverage.out"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(profile), "mode: ") != 1 || strings.Contains(string(profile), "incomplete") {
		t.Errorf("invalid merged coverage profile:\n%s", profile)
	}
	for _, leg := range []string{"Parallel", "Serialized"} {
		want := leg != failLeg || failedProfile != "missing"
		got := strings.Contains(string(profile), "/"+strings.ToLower(leg)+"/fixture.go:")
		if got != want {
			t.Errorf("%s coverage present = %t, want %t:\n%s", leg, got, want, profile)
		}
	}
	html, err := os.Stat(filepath.Join(dir, "coverage.html"))
	if err != nil {
		t.Fatal(err)
	}
	if html.Size() == 0 {
		t.Error("empty coverage report")
	}
}

// makeDryRunLines returns the matching command from each dry-run recipe line
// of goal. Finding none is a failure: a renamed recipe must not let the
// check pass by inspecting nothing.
func makeDryRunLines(t *testing.T, goal, invocation string, overrides ...string) []string {
	t.Helper()
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	toolchainWrite(t, filepath.Join(dir, "Makefile"), string(data))
	args := append([]string{"-n", goal, "VERSION=0.0.0-dev"}, overrides...)
	cmd := exec.Command("make", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make -n %s: %v\n%s", goal, err, out)
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if start := strings.Index(line, invocation); start >= 0 {
			// The paired recipe prints both invocations on one line. Inspect
			// each command by itself so its sibling's flags cannot satisfy it.
			command, _, _ := strings.Cut(line[start:], " ) || ")
			lines = append(lines, command)
		}
	}
	if len(lines) == 0 {
		t.Fatalf("make -n %s printed no line containing %q; the recipe changed and this check inspects nothing:\n%s", goal, invocation, out)
	}
	return lines
}

// A `test` run must always export WEFT_PACKAGE_TIMING_OUT and remove any
// earlier timing file before its legs run. Otherwise a `test` built through a
// path that never set the target-specific export (a bare `make test`, a
// different prerequisite order, or -j) would leave a stale file behind, and
// check-package-budgets would read it as the current run's timings: a false
// pass. The checker already fails on a missing file, so removing it is the
// fail-closed behaviour.
func TestMakeTestClearsStalePackageTimings(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeMakeTestFixture(t, dir, data)

	timing := filepath.Join(dir, "dist", "test-package-budgets.jsonl")
	if err := os.MkdirAll(filepath.Dir(timing), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := `{"Action":"pass","Package":"example.test/fixture/parallel","Elapsed":1}` + "\n"
	if err := os.WriteFile(timing, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	// The leg proves the shim saw the exported path, then writes nothing: a
	// run that fails before the parallel leg records timings.
	toolchainWrite(t, filepath.Join(dir, "fixture-timing-leg"), `#!/bin/sh
set -eu
echo "WEFT_PACKAGE_TIMING_OUT=$WEFT_PACKAGE_TIMING_OUT"
test "$WEFT_PACKAGE_TIMING_OUT" = "$EXPECT_TIMING"
`)

	cmd := exec.Command("make", "test", "VERSION=0.0.0-dev",
		"TIMING_SENSITIVE_PKGS=./serialized", "TIMING_SENSITIVE_PKG_RE=/serialized",
		"CHECK_PACKAGE_BUDGET_FILE="+timing,
		"test_parallel_command=sh fixture-timing-leg $(1) $(2)",
		"test_serial_command=sh fixture-timing-leg -count=1 -p=1 -parallel=1 $(1) $(2)")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "MAKEFLAGS=", "MFLAGS=", "MAKEFILES=", "GOWORK=off",
		"GOENV=off", "GOFLAGS=", "EXPECT_TIMING="+timing)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatalf("start make: %v", err)
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("make test exit %d:\n%s", code, out)
	}
	if !strings.Contains(string(out), "WEFT_PACKAGE_TIMING_OUT="+timing) {
		t.Errorf("test did not export WEFT_PACKAGE_TIMING_OUT to its leg:\n%s", out)
	}
	if _, err := os.Stat(timing); !os.IsNotExist(err) {
		t.Errorf("stale timing file survived a test run (stat err = %v):\n%s", err, out)
	}
}

// TestNoTargetSpecificVariables keeps the Makefile free of target-specific
// variable assignments. The check-shard inventory parser reads GNU Make's
// `make -p` database and cannot model them: GNU Make 4.x prints a
// target-specific assignment in the # Files section in a shape the parser
// records as a rule without the "Phony target" marker (or splits the real
// rule), so rule_for refuses a reachable gate such as `test`. This machine's
// GNU Make 3.81 hides the defect, which is why the CI-only failure was
// invisible locally. Set such a value inside the recipe's shell instead.
func TestNoTargetSpecificVariables(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	// ^<target>: [export ]<NAME> :=/+=/?=/=
	targetVariable := regexp.MustCompile(`(?m)^[A-Za-z0-9_.%/-]+:[ \t]+(export[ \t]+)?[A-Za-z_][A-Za-z0-9_]*[ \t]*[:+?]?=`)
	for i, line := range strings.Split(string(data), "\n") {
		if targetVariable.MatchString(line) {
			t.Errorf("Makefile:%d carries a target-specific variable assignment the check-shard `make -p` parser cannot model (GNU Make 4.x):\n  %s\nSet the value inside the recipe's shell instead.", i+1, line)
		}
	}
}

// Exercise real package discovery and the default exclusion pattern. Replace
// only the wrapper program and the unrelated serialized runner in a temp tree.
func TestCLIFamilyGateSelection(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeMakeTestFixture(t, dir, data)
	packages := []string{"internal/cli", "internal/cli/enrolltest", "internal/cli/foregroundtest", "internal/cli/recoverytest"}
	for _, pkg := range packages {
		toolchainWrite(t, filepath.Join(dir, pkg, "family_test.go"), "package fixture\n")
	}
	toolchainWrite(t, filepath.Join(dir, "tools/cli-test-build-context/main.go"), `package main
import("fmt";"os")
func main(){
 if os.Getenv("WEFT_PACKAGE_TIMING_OUT")==""{panic("missing timing output")}
 for _,arg:=range os.Args[1:]{fmt.Println("operand",arg)}
}
`)
	cmd := exec.Command("make", "-s", "test", "VERSION=0.0.0-dev", "test_serial_command=:")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "MAKEFLAGS=", "MFLAGS=", "MAKEFILES=", "GOWORK=off", "GOENV=off", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make test: %v\n%s", err, out)
	}
	if strings.Count(string(out), "limiter go run ./tools/cli-test-build-context") != 1 {
		t.Errorf("expected exactly one bounded invocation: %s", out)
	}
	for _, operand := range []string{"--", "test", "-count=1"} {
		if strings.Count(string(out), "operand "+operand+"\n") != 1 {
			t.Errorf("expected wrapper operand %s once:\n%s", operand, out)
		}
	}
	for _, pkg := range packages {
		if strings.Count(string(out), "operand example.test/fixture/"+pkg+"\n") != 1 {
			t.Errorf("expected %s once in ordinary leg:\n%s", pkg, out)
		}
	}
	t.Logf("parallel wrapper received\n%s", out)
}
