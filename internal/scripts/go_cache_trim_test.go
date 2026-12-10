package scripts

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const trimPreflight = "go-cache-trim-preflight"

// runTrimPreflight runs the preflight against a scratch GOCACHE whose trim.txt
// records age; it returns the script output and the stamp afterwards.
func runTrimPreflight(t *testing.T, cache string, age time.Duration) (string, int64) {
	t.Helper()
	stamp := filepath.Join(cache, "trim.txt")
	if err := os.WriteFile(stamp, []byte(strconv.FormatInt(time.Now().Add(-age).Unix(), 10)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./" + trimPreflight)
	cmd.Env = append(os.Environ(), "GOCACHE="+cache, "TMPDIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", trimPreflight, err, out)
	}
	raw, err := os.ReadFile(stamp)
	if err != nil {
		t.Fatal(err)
	}
	after, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		t.Fatalf("trim.txt unreadable after the preflight: %q", raw)
	}
	return string(out), after
}

func TestGoCacheTrimPreflightRefreshesStaleStamp(t *testing.T) {
	cache := t.TempDir()
	// 21 h is stale for the preflight but not yet for the go command (24 h):
	// the preflight must still be the one that trims. 30 h is stale for both.
	for _, age := range []time.Duration{21 * time.Hour, 30 * time.Hour} {
		start := time.Now().Unix()
		out, after := runTrimPreflight(t, cache, age)
		if after < start {
			t.Fatalf("stamp %d not refreshed for a %s-old stamp (start %d):\n%s", after, age, start, out)
		}
		if !strings.Contains(out, "trimmed ") || !strings.Contains(out, "s (stamp was ") {
			t.Fatalf("trim duration not logged for a %s-old stamp:\n%s", age, out)
		}
	}
}

func TestGoCacheTrimPreflightSkipsFreshStamp(t *testing.T) {
	cache := t.TempDir()
	before := time.Now().Add(-time.Hour).Unix()
	out, after := runTrimPreflight(t, cache, time.Hour)
	if after != before {
		t.Fatalf("fresh stamp changed from %d to %d:\n%s", before, after, out)
	}
	if !strings.Contains(out, "not due") {
		t.Fatalf("skip not reported:\n%s", out)
	}
	entries, err := os.ReadDir(cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("a skipped preflight ran a build: cache holds %d entries", len(entries))
	}
}

// makeDatabase returns `make -pq <goal>` for the Makefile in dir.
func makeDatabase(t *testing.T, dir, goal string) string {
	t.Helper()
	cmd := exec.Command("make", "-pq", goal)
	cmd.Dir = dir
	out, _ := cmd.CombinedOutput() // -q exits 1 when the goal is out of date
	if !strings.Contains(string(out), "# Make data base") {
		t.Fatalf("no make database for %s:\n%s", goal, out)
	}
	return string(out)
}

// gatesMissingTrimPreflight reads the gate lists and every rule from the make
// database and returns the toolchain gates that do not order after the trim.
func gatesMissingTrimPreflight(t *testing.T, db string) []string {
	t.Helper()
	vars := map[string][]string{}
	rules := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(db))
	scanner.Buffer(make([]byte, 1<<20), 1<<22)
	for scanner.Scan() {
		line := scanner.Text()
		for _, name := range []string{"CHECK_IMPL_GATES", "TRANSITIVE_GO_TOOLCHAIN_GATES"} {
			if value, ok := strings.CutPrefix(line, name+" := "); ok {
				vars[name] = strings.Fields(value)
			}
		}
		if target, deps, ok := strings.Cut(line, ": "); ok && !strings.ContainsAny(target, " \t#=") {
			rules[target] += " " + deps
		}
	}
	if len(vars["CHECK_IMPL_GATES"]) == 0 || len(vars["TRANSITIVE_GO_TOOLCHAIN_GATES"]) == 0 {
		t.Fatal("gate lists not found in the make database; the check would be vacuous")
	}
	var missing []string
	for _, gate := range append(vars["CHECK_IMPL_GATES"], vars["TRANSITIVE_GO_TOOLCHAIN_GATES"]...) {
		_, orderOnly, _ := strings.Cut(rules[gate], "|")
		if !strings.Contains(" "+orderOnly+" ", " "+trimPreflight+" ") {
			missing = append(missing, gate)
		}
	}
	return missing
}

func TestGoCacheTrimPreflightOrdersEveryToolchainGate(t *testing.T) {
	if missing := gatesMissingTrimPreflight(t, makeDatabase(t, "../..", "check-full-impl")); len(missing) != 0 {
		t.Fatalf("toolchain gates that can absorb the daily cache trim: %v", missing)
	}
	// Goal scoping: other goals keep their graphs.
	if missing := gatesMissingTrimPreflight(t, makeDatabase(t, "../..", "build")); len(missing) == 0 {
		t.Fatal("the trim preflight leaked outside check-full-impl")
	}
}

// Watched failure: drop the prerequisite from one gate and the check names it.
func TestGoCacheTrimPreflightOrderingMutation(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	const rule = "$(CHECK_IMPL_GATES) $(TRANSITIVE_GO_TOOLCHAIN_GATES): | " + trimPreflight
	if strings.Count(string(data), rule) != 1 {
		t.Fatalf("trim ordering rule not found exactly once: %q", rule)
	}
	dir := t.TempDir()
	mutant := strings.Replace(string(data), rule, "$(filter-out vet,$(CHECK_IMPL_GATES)) $(TRANSITIVE_GO_TOOLCHAIN_GATES): | "+trimPreflight, 1)
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(mutant), 0o600); err != nil { // #nosec G703 -- dir is this test's own t.TempDir.
		t.Fatal(err)
	}
	missing := gatesMissingTrimPreflight(t, makeDatabase(t, dir, "check-full-impl"))
	if len(missing) != 1 || missing[0] != "vet" {
		t.Fatalf("mutation dropping vet's trim prerequisite reported %v, want [vet]", missing)
	}
	t.Log("MUTATION: removing the trim prerequisite from vet is reported")
}
