package freshness

// Mode is the evaluation mode that produced an assessment: which authority was
// consulted for currency. The set is closed.
type Mode string

const (
	// ModeSource compares the build revision against the source checkout
	// recorded at build time.
	ModeSource Mode = "source"

	// ModeDistribution accepts an affirmatively identified distribution build;
	// source comparison is inapplicable rather than unanswered.
	ModeDistribution Mode = "distribution"

	// ModeDisabled is the mode reported when enforcement was opted out of.
	ModeDisabled Mode = "disabled"
)

// AllModes returns the canonical, ordered list of every Mode. The returned
// slice is a fresh allocation each call so callers may safely mutate it.
func AllModes() []Mode {
	return []Mode{ModeSource, ModeDistribution, ModeDisabled}
}
