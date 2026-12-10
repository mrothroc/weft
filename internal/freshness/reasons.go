package freshness

// Reason qualifies a non-current freshness State with the specific evidence
// that produced it. The set is closed.
//
// The values are distinctive tokens with underscores in every word, chosen so
// that a bare occurrence in source is unambiguously this vocabulary. Contrast
// the State values, which are ordinary English words.
//
// Exhaustiveness over this set is enforced by tests in the consumers, not
// asserted here: internal/mcp's TestStalenessRemedyExhaustiveOverVocabulary
// fails if a reason acquires no remedy case (or list entry), so this package
// does not need to know anything about its consumers. See also
// tools/lint-freshness-vocab, which fails a bare reason literal at any site
// outside this package.
type Reason string

const (
	ReasonBinaryRebuiltAfterStart Reason = "binary_rebuilt_after_start"
	ReasonBuildProvenanceConflict Reason = "build_provenance_conflict"
	ReasonBuildProvenanceInvalid  Reason = "build_provenance_invalid"
	ReasonBuildProvenanceMissing  Reason = "build_provenance_missing"
	ReasonDirtyBuild              Reason = "dirty_build"
	ReasonExecutableUnavailable   Reason = "executable_unavailable"
	ReasonSourceMissing           Reason = "source_missing"
	ReasonSourceProbeFailed       Reason = "source_probe_failed"
	ReasonSourceRepositoryInvalid Reason = "source_repository_invalid"
	ReasonSourceRevisionMismatch  Reason = "source_revision_mismatch"
	ReasonSourceRootUnknown       Reason = "source_root_unknown"
	ReasonStalenessCheckDisabled  Reason = "staleness_check_disabled"
)

// AllReasons returns the canonical, ordered list of every Reason. It is the
// single enumeration the doc generator, the remedy-exhaustiveness test and the
// vocabulary guard all read, so adding a reason here makes each of them notice.
// The returned slice is a fresh allocation each call so callers may safely
// mutate it.
func AllReasons() []Reason {
	return []Reason{
		ReasonBinaryRebuiltAfterStart,
		ReasonBuildProvenanceConflict,
		ReasonBuildProvenanceInvalid,
		ReasonBuildProvenanceMissing,
		ReasonDirtyBuild,
		ReasonExecutableUnavailable,
		ReasonSourceMissing,
		ReasonSourceProbeFailed,
		ReasonSourceRepositoryInvalid,
		ReasonSourceRevisionMismatch,
		ReasonSourceRootUnknown,
		ReasonStalenessCheckDisabled,
	}
}
