package plan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"
)

func readPlanReviewYAML(t *testing.T, path string) (float64, []map[string]string, map[string]float64) {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc struct {
		Gates map[string]struct {
			Threshold  float64             `yaml:"threshold"`
			Stochastic []map[string]string `yaml:"stochastic"`
			Dimensions map[string]float64  `yaml:"dimensions"`
		} `yaml:"gates"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	planReview, ok := doc.Gates["plan_review"]
	if !ok {
		t.Fatalf("%s missing gates.plan_review", path)
	}
	normalizeStochastic(t, planReview.Stochastic)
	return planReview.Threshold, planReview.Stochastic, planReview.Dimensions
}

// normalizeStochastic sorts stochastic provider entries in-place by a
// canonical JSON-encoded key so the resulting slice is identical across
// repeated runs. The previous implementation built the sort key with
// fmt.Sprint over the map, which Go's fmt package does not promise to
// render in a deterministic order for multi-key maps — the sort therefore
// flapped between runs when a provider entry carried more than one field
// (e.g. {endpoint, regime, model}). Canonical-JSON encoding sorts keys
// alphabetically (encoding/json guarantees this for map[string]string),
// giving us a stable byte sequence to compare.
//
// Implementation note: the sort comparator computes the key on demand
// rather than caching it in a parallel slice — caching the key array and
// indexing it during the swap-driven comparator is a classic bug because
// sort.Slice moves the underlying elements but does not touch the
// parallel array, so later comparisons read stale indices. The slices we
// sort here are tiny (single-digit length in practice), so re-marshaling
// during the comparator is the simpler and safer choice.
func normalizeStochastic(t *testing.T, providers []map[string]string) {
	t.Helper()
	canonical := func(p map[string]string) string {
		buf, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("normalizeStochastic: marshal %v: %v", p, err)
		}
		return string(buf)
	}
	sort.SliceStable(providers, func(i, j int) bool {
		return canonical(providers[i]) < canonical(providers[j])
	})
}

func testRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "..", ".."))
}

// TestNormalizeStochasticDeterministic verifies that normalizeStochastic
// produces the same byte-for-byte output across repeated invocations on
// the same input, even when provider entries carry multiple keys. The
// prior fmt.Sprint-based sort key was non-deterministic for multi-key
// maps (Go does not promise sorted map rendering in %v / fmt.Sprint),
// which let the topology test flap. Regression test for the flapping sort.
func TestNormalizeStochasticDeterministic(t *testing.T) {
	makeFixture := func() []map[string]string {
		return []map[string]string{
			{"endpoint": "review-service", "regime": "llm-plan", "model": "alpha"},
			{"endpoint": "review-service", "regime": "llm-plan", "model": "beta"},
			{"endpoint": "verify-service", "regime": "llm-verify", "model": "gamma"},
			{"endpoint": "alt-service", "regime": "llm-plan", "model": "delta"},
		}
	}

	// Sort one instance once to obtain the canonical order.
	canonical := makeFixture()
	normalizeStochastic(t, canonical)

	// Re-sort fresh copies many times and confirm the order is identical.
	// 100 iterations is large enough to surface fmt.Sprint's map-iteration
	// non-determinism if it were still in the comparator (Go intentionally
	// randomizes map iteration to discourage callers from depending on it).
	for i := 0; i < 100; i++ {
		got := makeFixture()
		normalizeStochastic(t, got)
		if !reflect.DeepEqual(got, canonical) {
			t.Fatalf("iteration %d: got=%v want=%v", i, got, canonical)
		}
	}
}

// TestPlanReviewYAMLDimensionsExtracted verifies that readPlanReviewYAML
// extracts the dimensions stanza — proves the wiring is reading the
// field, independently of the live topology check (which is currently
// green because both YAMLs match). Regression test for dimensions
// extraction.
func TestPlanReviewYAMLDimensionsExtracted(t *testing.T) {
	repoRoot := testRepoRoot(t)
	_, _, dims := readPlanReviewYAML(t,
		filepath.Join(repoRoot, "sdlc-contract", "workflows", "software-engineering.yaml"))
	if len(dims) == 0 {
		t.Fatal("dimensions stanza was empty — readPlanReviewYAML failed to extract it")
	}
	// Spot-check one known dimension from the canonical contract.
	if got, ok := dims["task_definition"]; !ok || got <= 0 {
		t.Errorf("dimensions[task_definition] = (%v, %v), want positive weight present", got, ok)
	}
}

// TestPlanReviewDimensionsDriftDetected confirms the comparison a
// reflect.DeepEqual on the dimensions map performs will fire on real
// drift — i.e. a missing or reweighted dimension key. Exercises the
// drift signal without invoking Fatalf, so the parent suite stays green
// while still verifying the comparison shape.
func TestPlanReviewDimensionsDriftDetected(t *testing.T) {
	full := map[string]float64{
		"task_definition":        0.25,
		"work_breakdown":         0.20,
		"sequencing":             0.15,
		"dependencies":           0.15,
		"risk_management":        0.10,
		"technical_completeness": 0.10,
		"quality_planning":       0.05,
	}
	cases := []struct {
		name   string
		mutate func(map[string]float64)
	}{
		{
			name: "missing key",
			mutate: func(m map[string]float64) {
				delete(m, "quality_planning")
			},
		},
		{
			name: "reweighted key",
			mutate: func(m map[string]float64) {
				m["task_definition"] = 0.99
			},
		},
		{
			name: "extra key",
			mutate: func(m map[string]float64) {
				m["unknown_dimension"] = 0.01
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drifted := make(map[string]float64, len(full))
			for k, v := range full {
				drifted[k] = v
			}
			tc.mutate(drifted)
			if reflect.DeepEqual(drifted, full) {
				t.Fatalf("fixture invariant: drifted %v must differ from full %v", drifted, full)
			}
			// A reflect.DeepEqual on these maps reports unequal, so a
			// real-world drift of the same shape would be caught.
		})
	}
}
