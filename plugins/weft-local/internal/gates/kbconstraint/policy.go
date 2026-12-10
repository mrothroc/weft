package kbconstraint

// KnowledgeResolutionPolicy centralizes the knowledge-base resolution limits
// that were previously hardcoded at their call sites. Consumers receive the
// policy by injection (constructor or functional option) and read every
// limit from it — no literals in gate or runner logic:
//
//   - MaxQueryTerms: cap on domain terms extracted from a document for KB
//     queries (KBConstraintGate term extraction; formerly a literal 10).
//   - DecisionsPerTermLimit: per-term KB decision-search limit
//     (KBConstraintGate.Check; formerly a literal 5).
//   - HumanDecisionLookupLimit: KB hits consulted when resolving a
//     HUMAN_DECISION finding against prior decisions
//     (PluginReviewGateRunner.resolveKnowledgeBackedFindings; formerly a
//     literal 3).
//
// The zero value is NOT a valid policy; Normalized() maps non-positive
// fields to the defaults so a partially-populated policy can never disable
// lookups or remove caps (fail-safe).
type KnowledgeResolutionPolicy struct {
	MaxQueryTerms            int
	DecisionsPerTermLimit    int
	HumanDecisionLookupLimit int
}

// DefaultKnowledgeResolutionPolicy returns the canonical limits. The values
// reproduce the previously hardcoded behavior exactly.
func DefaultKnowledgeResolutionPolicy() KnowledgeResolutionPolicy {
	return KnowledgeResolutionPolicy{
		MaxQueryTerms:            10,
		DecisionsPerTermLimit:    5,
		HumanDecisionLookupLimit: 3,
	}
}

// Normalized returns a copy with every non-positive field replaced by its
// default. Always call this (or rely on a constructor that does) before
// reading limits.
func (p KnowledgeResolutionPolicy) Normalized() KnowledgeResolutionPolicy {
	def := DefaultKnowledgeResolutionPolicy()
	if p.MaxQueryTerms <= 0 {
		p.MaxQueryTerms = def.MaxQueryTerms
	}
	if p.DecisionsPerTermLimit <= 0 {
		p.DecisionsPerTermLimit = def.DecisionsPerTermLimit
	}
	if p.HumanDecisionLookupLimit <= 0 {
		p.HumanDecisionLookupLimit = def.HumanDecisionLookupLimit
	}
	return p
}

// QueryTerms extracts significant domain terms from text for KB search,
// capped at the policy's MaxQueryTerms.
func (p KnowledgeResolutionPolicy) QueryTerms(text string) []string {
	return extractDomainTerms(text, p.Normalized().MaxQueryTerms)
}
