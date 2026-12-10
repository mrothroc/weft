package freshness

import "testing"

// These tables pin every constant to the exact literal string that reaches the
// wire. They are the regression lock described in doc.go: an edit that changes
// a value fails here rather than silently changing what operators and scripts
// read out of the daemon_freshness envelope.
var (
	wantStates = map[State]string{
		StateCurrent:      "current",
		StateDisabled:     "disabled",
		StateStale:        "stale",
		StateUnverifiable: "unverifiable",
	}
	wantReasons = map[Reason]string{
		ReasonBinaryRebuiltAfterStart: "binary_rebuilt_after_start",
		ReasonBuildProvenanceConflict: "build_provenance_conflict",
		ReasonBuildProvenanceInvalid:  "build_provenance_invalid",
		ReasonBuildProvenanceMissing:  "build_provenance_missing",
		ReasonDirtyBuild:              "dirty_build",
		ReasonExecutableUnavailable:   "executable_unavailable",
		ReasonSourceMissing:           "source_missing",
		ReasonSourceProbeFailed:       "source_probe_failed",
		ReasonSourceRepositoryInvalid: "source_repository_invalid",
		ReasonSourceRevisionMismatch:  "source_revision_mismatch",
		ReasonSourceRootUnknown:       "source_root_unknown",
		ReasonStalenessCheckDisabled:  "staleness_check_disabled",
	}
	wantModes = map[Mode]string{
		ModeSource:       "source",
		ModeDistribution: "distribution",
		ModeDisabled:     "disabled",
	}
	wantCurrencyScopes = map[CurrencyScope]string{
		CurrencyNotAssessed:    "not_assessed",
		CurrencySourceRevision: "source_revision",
		CurrencyImageIdentity:  "image_identity",
	}
)

// TestWireValuesAreFrozen is the AC7 regression lock for the vocabulary it owns.
func TestWireValuesAreFrozen(t *testing.T) {
	for v, want := range wantStates {
		if string(v) != want {
			t.Errorf("State %v has wire value %q, want %q", v, string(v), want)
		}
	}
	for v, want := range wantReasons {
		if string(v) != want {
			t.Errorf("Reason %v has wire value %q, want %q", v, string(v), want)
		}
	}
	for v, want := range wantModes {
		if string(v) != want {
			t.Errorf("Mode %v has wire value %q, want %q", v, string(v), want)
		}
	}
	for v, want := range wantCurrencyScopes {
		if string(v) != want {
			t.Errorf("CurrencyScope %v has wire value %q, want %q", v, string(v), want)
		}
	}
}

// TestAllStatesIsTotalAndUnique proves the enumerator is a total, duplicate-free
// cover of the closed set. A constant declared but not enumerated (or listed
// twice) fails here, which is what lets AllReasons be the single source the
// generator, the exhaustiveness test and the guard read.
func TestAllStatesIsTotalAndUnique(t *testing.T) {
	assertEnumerator(t, "AllStates", len(wantStates), toStrings(AllStates()), keysOf(wantStates))
}

func TestAllReasonsIsTotalAndUnique(t *testing.T) {
	assertEnumerator(t, "AllReasons", len(wantReasons), toStrings(AllReasons()), keysOf(wantReasons))
}

func TestAllModesIsTotalAndUnique(t *testing.T) {
	assertEnumerator(t, "AllModes", len(wantModes), toStrings(AllModes()), keysOf(wantModes))
}

func TestAllCurrencyScopesIsTotalAndUnique(t *testing.T) {
	assertEnumerator(t, "AllCurrencyScopes", len(wantCurrencyScopes), toStrings(AllCurrencyScopes()), keysOf(wantCurrencyScopes))
}

// TestAllReasonsAreDistinctive locks in the property the AC4 guard depends on:
// a Reason value is distinguishable from ordinary source text (an underscore in
// every word), unlike the State values which are ordinary English words.
func TestAllReasonsAreDistinctive(t *testing.T) {
	for _, r := range AllReasons() {
		if !hasUnderscore(string(r)) {
			t.Errorf("Reason %q lacks an underscore; it would not be distinctive enough for a value-census guard", string(r))
		}
	}
}

// TestEnumeratorsReturnFreshSlices proves the documented allocation contract:
// mutating the returned slice must not corrupt a later call.
func TestEnumeratorsReturnFreshSlices(t *testing.T) {
	first := AllReasons()
	if len(first) == 0 {
		t.Fatal("AllReasons returned an empty slice")
	}
	first[0] = "mutated"
	if string(AllReasons()[0]) == "mutated" {
		t.Error("AllReasons returned a slice sharing backing storage across calls")
	}
}

func assertEnumerator(t *testing.T, name string, wantCount int, got []string, want map[string]bool) {
	t.Helper()
	if len(got) != wantCount {
		t.Fatalf("%s returned %d values, want %d (a constant declared but not enumerated, or listed twice)", name, len(got), wantCount)
	}
	seen := make(map[string]bool, len(got))
	for _, v := range got {
		if seen[v] {
			t.Errorf("%s lists %q more than once", name, v)
		}
		seen[v] = true
		if !want[v] {
			t.Errorf("%s lists %q, which is not a pinned wire value", name, v)
		}
	}
	for v := range want {
		if !seen[v] {
			t.Errorf("%s omits %q, which is a pinned wire value", name, v)
		}
	}
}

func toStrings[T ~string](vs []T) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = string(v)
	}
	return out
}

func toSet[V ~string](m map[V]string) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[string(k)] = true
	}
	return out
}

func keysOf[V ~string](m map[V]string) map[string]bool { return toSet(m) }

func hasUnderscore(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '_' {
			return true
		}
	}
	return false
}
