package plan_test

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"testing"

	plangate "wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	plantestutil "wefthq.dev/weft/plugins/weft-local/internal/gates/plan/plantestutil"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// updateGolden regenerates the cross-repo corpus golden file. Run with:
//
//	go test ./plugins/weft-local/internal/gates/plan -run TestCrossRepoCorpusBehavior_Local -update
//
// After regenerating LOCALLY, copy the new golden into the cloud repo at
// the same relative path so both sides agree on the expected output.
var updateGolden = flag.Bool("update", false, "regenerate the cross-repo corpus golden")

// TestCrossRepoCorpusBehavior_Local is the weft-side half of the cross-repo
// behavioral equivalence check. It runs every fixture in testdata/cross_repo_corpus
// through the shared completeness and design-coverage gates, canonicalizes the findings, and
// asserts the output matches the shared golden file.
//
// The cloud side has a sibling test that runs the same fixtures through the
// cloud plugin's gate implementations and asserts against a byte-identical golden
// file. So long as both sides assert against the same bytes, behavioral
// equivalence is enforced transitively without either side needing to invoke
// the other.
//
// When this test fails:
//   - If only this side fails: weft-local diverged from the contract.
//   - If only the sibling plugin side fails: that plugin diverged.
//   - If both fail with the same diff: a fixture changed; regenerate the
//     golden in BOTH repos with -update and review the diff.
//
// Failure messages name the fixture and gate so you can attribute the divergence.
func TestCrossRepoCorpusBehavior_Local(t *testing.T) {
	corpusDir := corpusDirOrSkip(t)
	goldenPath := filepath.Join(corpusDir, "golden.json")

	fixtures, err := plantestutil.LoadCorpus(corpusDir)
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	if len(fixtures) == 0 {
		t.Fatalf("corpus dir %s contained no *.json fixtures", corpusDir)
	}

	got := runLocalCorpus(t, fixtures)

	if *updateGolden {
		writeGolden(t, goldenPath, got)
		t.Logf("updated golden %s with %d gate-results", goldenPath, len(got))
		return
	}

	want := readGolden(t, goldenPath)
	assertGateResultsEqual(t, "weft-local", want, got)
}

// runLocalCorpus runs the shared gates that the cloud-side harness compares.
// Local planning advisories have their own corpus disposition test.
func runLocalCorpus(t *testing.T, fixtures []plantestutil.FixtureFile) []plantestutil.GateResult {
	t.Helper()

	gates := []gate.Gate[plangate.PlanInput]{
		plangate.NewCompletenessGate(),
		plangate.NewDesignCoverageGate(),
	}

	results := make([]plantestutil.GateResult, 0, len(fixtures)*len(gates))
	for _, fixture := range fixtures {
		input := plangate.PlanInput{
			Tasks: fixture.ToPlanTasks(),
		}
		for _, g := range gates {
			findings, err := g.Check(context.Background(), input)
			if err != nil {
				t.Fatalf("fixture %q gate %q: Check error: %v", fixture.Name, g.Name(), err)
			}
			results = append(results, plantestutil.GateResult{
				Fixture: fixture.Name,
				Gate:    g.Name(),
				Findings: plantestutil.CanonicalizeFindings(findings, func(f gate.Finding) plantestutil.CanonicalFinding {
					return plantestutil.CanonicalFinding{
						Severity: f.Severity,
						Category: f.Category,
						Message:  f.Message,
					}
				}),
			})
		}
	}

	// Sort by (fixture, gate) so output is deterministic across runs.
	sort.Slice(results, func(i, j int) bool {
		if results[i].Fixture != results[j].Fixture {
			return results[i].Fixture < results[j].Fixture
		}
		return results[i].Gate < results[j].Gate
	})
	return results
}

// assertGateResultsEqual compares the produced corpus output against the
// expected golden, attributing any divergence to the specific (fixture, gate)
// that produced it. Failure attribution is the whole point of this test —
// "the output diff is large" is not actionable; "fixture 04 plan-completeness
// produced HIGH/Task Definition/'task X has no AC' which is missing from the
// golden" is.
func assertGateResultsEqual(t *testing.T, side string, want, got []plantestutil.GateResult) {
	t.Helper()

	wantByKey := indexGateResults(want)
	gotByKey := indexGateResults(got)

	var failures []string
	for key, wantRes := range wantByKey {
		gotRes, ok := gotByKey[key]
		if !ok {
			failures = append(failures, formatMissing(side, key, wantRes, "missing on this side"))
			continue
		}
		if diff := diffFindings(wantRes.Findings, gotRes.Findings); diff != "" {
			failures = append(failures,
				"divergence in fixture="+key.fixture+" gate="+key.gate+" side="+side+":\n"+diff)
		}
	}
	for key, gotRes := range gotByKey {
		if _, ok := wantByKey[key]; !ok {
			failures = append(failures, formatMissing(side, key, gotRes, "not present in golden"))
		}
	}

	if len(failures) > 0 {
		sort.Strings(failures)
		t.Fatalf("cross-repo corpus behavior diverged on side=%s:\n  - %s\n\nIf the divergence is intentional, regenerate the golden with -update in BOTH repos and review.",
			side, joinIndented(failures))
	}
}

type resultKey struct {
	fixture string
	gate    string
}

func indexGateResults(results []plantestutil.GateResult) map[resultKey]plantestutil.GateResult {
	out := make(map[resultKey]plantestutil.GateResult, len(results))
	for _, r := range results {
		out[resultKey{fixture: r.Fixture, gate: r.Gate}] = r
	}
	return out
}

// diffFindings returns a human-readable difference between two finding
// slices, or "" if they are equal. We intentionally do not pull in a diff
// library — this is a test helper, the slices are small, and having a
// hand-rolled message lets us attribute "missing on left" vs "missing on
// right" in the same idiom as the topology check.
func diffFindings(want, got []plantestutil.CanonicalFinding) string {
	if len(want) == 0 && len(got) == 0 {
		return ""
	}
	wantSet := make(map[plantestutil.CanonicalFinding]int, len(want))
	for _, f := range want {
		wantSet[f]++
	}
	gotSet := make(map[plantestutil.CanonicalFinding]int, len(got))
	for _, f := range got {
		gotSet[f]++
	}

	var missingOnGot, extraOnGot []plantestutil.CanonicalFinding
	for f, n := range wantSet {
		if gotSet[f] < n {
			for i := 0; i < n-gotSet[f]; i++ {
				missingOnGot = append(missingOnGot, f)
			}
		}
	}
	for f, n := range gotSet {
		if wantSet[f] < n {
			for i := 0; i < n-wantSet[f]; i++ {
				extraOnGot = append(extraOnGot, f)
			}
		}
	}

	if len(missingOnGot) == 0 && len(extraOnGot) == 0 {
		return ""
	}

	sortFindings(missingOnGot)
	sortFindings(extraOnGot)

	var out string
	for _, f := range missingOnGot {
		out += "    - missing (in golden, not in this side): " + formatFinding(f) + "\n"
	}
	for _, f := range extraOnGot {
		out += "    - extra   (in this side, not in golden): " + formatFinding(f) + "\n"
	}
	return out
}

func sortFindings(findings []plantestutil.CanonicalFinding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Severity != findings[j].Severity {
			return findings[i].Severity < findings[j].Severity
		}
		if findings[i].Category != findings[j].Category {
			return findings[i].Category < findings[j].Category
		}
		return findings[i].Message < findings[j].Message
	})
}

func formatFinding(f plantestutil.CanonicalFinding) string {
	return f.Severity + " | " + f.Category + " | " + f.Message
}

func formatMissing(side string, key resultKey, res plantestutil.GateResult, reason string) string {
	return "fixture=" + key.fixture + " gate=" + key.gate + " side=" + side + ": " + reason +
		" (had " + countFindings(res.Findings) + " findings)"
}

func countFindings(findings []plantestutil.CanonicalFinding) string {
	return strconv.Itoa(len(findings))
}

func joinIndented(lines []string) string {
	out := ""
	for i, line := range lines {
		if i > 0 {
			out += "\n  - "
		}
		out += line
	}
	return out
}

// readGolden reads the shared golden file. Failure to read is fatal; this
// is a contract the cross-repo guarantee depends on. If the golden is
// missing, regenerate with -update on this side and copy to the cloud.
func readGolden(t *testing.T, path string) []plantestutil.GateResult {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v\n\nFirst-time setup: regenerate with `go test -run TestCrossRepoCorpusBehavior_Local -update` in this repo, then copy the resulting golden.json to the cloud repo at the matching path.", path, err)
	}
	var out []plantestutil.GateResult
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("parse golden %s: %v", path, err)
	}
	return out
}

func writeGolden(t *testing.T, path string, results []plantestutil.GateResult) {
	t.Helper()
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		t.Fatalf("marshal golden: %v", err)
	}
	// Trailing newline so editors and `git diff` are happy.
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write golden %s: %v", path, err)
	}
}

// corpusDirOrSkip resolves the corpus directory relative to the test source
// file rather than relative to the working directory, which Go test sets to
// the package directory but which is fragile under tooling like `go test
// ./...` invoked from the repo root.
func corpusDirOrSkip(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(file), "testdata", "cross_repo_corpus")
}
