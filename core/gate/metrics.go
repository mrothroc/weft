package gate

import "sync"

// MetricsCollector accumulates batches of GateResult and computes
// Gate Analysis metrics: omega (overlap), Gamma (coverage matrix),
// rho (corruption density), and redundancy.
//
// It is safe for concurrent use.
type MetricsCollector struct {
	mu sync.Mutex

	// Each "case" is one call to Record with a batch of results.
	cases [][]GateResult
}

// NewMetricsCollector returns a ready-to-use collector.
func NewMetricsCollector() *MetricsCollector {
	return &MetricsCollector{}
}

// Record feeds a batch of gate results from one evaluation case.
// A case represents a single artifact evaluated by multiple gates.
func (m *MetricsCollector) Record(results []GateResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Deep-copy each result so the caller can reuse, grow, or mutate the
	// passed slice (and its Violations/Annotations slices) after Record
	// returns without corrupting recorded data. Copying only the outer
	// slice is insufficient: the per-result Violations and Annotations
	// slice headers would still alias the caller's backing arrays, so a
	// caller that pools/reuses GateResults would mutate our snapshot.
	cp := make([]GateResult, 0, len(results))
	for _, r := range results {
		if r.IsNotApplicable() {
			continue
		}
		rc := r
		if r.Violations != nil {
			rc.Violations = make([]Violation, len(r.Violations))
			copy(rc.Violations, r.Violations)
		}
		// Annotations entries are opaque, in-process pointers we never
		// inspect; we cannot meaningfully deep-copy the pointed-to
		// values without violating that neutrality. Cloning the slice
		// header is enough to stop the caller appending/reslicing into
		// our snapshot.
		if r.Annotations != nil {
			rc.Annotations = make([]any, len(r.Annotations))
			copy(rc.Annotations, r.Annotations)
		}
		cp = append(cp, rc)
	}
	m.cases = append(m.cases, cp)
}

// Omega computes the overlap ratio across all recorded gates.
//
//	omega = 1 - |union(E_i)| / sum(|E_i|)
//
// where E_i is the set of violation types reported by gate i across
// all cases. Omega = 0 means gates are fully independent (no shared
// violation types). Omega approaches 1 when gates fully overlap.
//
// Returns 0 if no violations have been recorded.
func (m *MetricsCollector) Omega() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Per-gate violation-type sets.
	gateViolTypes := make(map[string]map[string]bool)

	for _, batch := range m.cases {
		for _, r := range batch {
			if _, ok := gateViolTypes[r.GateName]; !ok {
				gateViolTypes[r.GateName] = make(map[string]bool)
			}
			for _, v := range r.Violations {
				gateViolTypes[r.GateName][v.Type] = true
			}
		}
	}

	// sum(|E_i|)
	var sumSizes int
	for _, s := range gateViolTypes {
		sumSizes += len(s)
	}
	if sumSizes == 0 {
		return 0
	}

	// |union(E_i)|
	union := make(map[string]bool)
	for _, s := range gateViolTypes {
		for t := range s {
			union[t] = true
		}
	}

	return 1.0 - float64(len(union))/float64(sumSizes)
}

// CoverageMatrix returns Gamma[gateName][violationType], the
// probability that a gate catches a given violation type.
//
//	Gamma[k][alpha] = P(F_k | V_{k,alpha})
//	               = (cases where gate k reported violation type alpha) /
//	                 (total cases where gate k was evaluated)
//
// Both numerator and denominator count CASES (each case == one artifact),
// using set membership: a violation type counts at most once per case for a
// gate regardless of how many times it (or the gate) appears within that
// case's batch. The numerator is therefore always <= the denominator, so the
// returned probability is provably bounded to [0, 1].
//
// Low values indicate blind spots for that gate/type combination.
func (m *MetricsCollector) CoverageMatrix() map[string]map[string]float64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Count how many cases each gate appears in.
	gateCaseCount := make(map[string]int)
	// Count how many cases each gate reported each violation type.
	gateTypeHits := make(map[string]map[string]int)

	for _, batch := range m.cases {
		// Track which gates appear in this case, and which (gate, type)
		// pairs were reported AT LEAST ONCE in this case. Gamma is a
		// conditional probability P(F_k | V_{k,alpha}) bounded to [0,1];
		// it is per-case set membership, NOT a count of violation
		// occurrences. Counting raw occurrences let a gate that reports
		// the same type twice in one case (or appears in multiple
		// results within one case) push the numerator above the
		// denominator (number of cases), producing a probability > 1
		// in violation of the docstring contract.
		seen := make(map[string]bool)
		typeSeenThisCase := make(map[string]map[string]bool)
		for _, r := range batch {
			if !seen[r.GateName] {
				seen[r.GateName] = true
				gateCaseCount[r.GateName]++
			}
			if _, ok := gateTypeHits[r.GateName]; !ok {
				gateTypeHits[r.GateName] = make(map[string]int)
			}
			if _, ok := typeSeenThisCase[r.GateName]; !ok {
				typeSeenThisCase[r.GateName] = make(map[string]bool)
			}
			for _, v := range r.Violations {
				typeSeenThisCase[r.GateName][v.Type] = true
			}
		}
		// Fold this case's per-gate type set into the cross-case tally,
		// incrementing each (gate, type) by at most one for this case.
		for gateName, types := range typeSeenThisCase {
			for vtype := range types {
				gateTypeHits[gateName][vtype]++
			}
		}
	}

	gamma := make(map[string]map[string]float64)
	for gate, typeHits := range gateTypeHits {
		gamma[gate] = make(map[string]float64)
		total := gateCaseCount[gate]
		if total == 0 {
			continue
		}
		for vtype, hits := range typeHits {
			gamma[gate][vtype] = float64(hits) / float64(total)
		}
	}

	return gamma
}

// CorruptionDensity returns rho for a named gate.
//
//	rho = P(corrupt AND E) / P(E)
//
// where E is the elimination set (gate failed and flagged the artifact
// for elimination) and "corrupt" means the gate found violations.
// For a perfect necessary-condition gate with zero false positives,
// rho = 1 because every elimination is backed by real violations.
//
// Returns 0 if the gate has never placed an artifact in the
// elimination set.
func (m *MetricsCollector) CorruptionDensity(gateName string) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	var eliminations int // |E|: cases where gate put artifact in elimination set
	var corruptElims int // |corrupt AND E|: eliminations with violations

	// rho is a probability ratio P(corrupt AND E)/P(E) over CASES (one
	// case == one artifact). Aggregate per case so a gate that emits
	// multiple results for the same artifact within one batch is not
	// double-counted, which would bias the ratio.
	for _, batch := range m.cases {
		var eliminated, corrupt bool
		for _, r := range batch {
			if r.GateName != gateName {
				continue
			}
			if r.EliminationSet {
				eliminated = true
				if len(r.Violations) > 0 {
					corrupt = true
				}
			}
		}
		if eliminated {
			eliminations++
			if corrupt {
				corruptElims++
			}
		}
	}

	if eliminations == 0 {
		return 0
	}

	return float64(corruptElims) / float64(eliminations)
}

// Redundancy returns the redundancy metric for a named gate.
//
//	redundancy = 1 - P(F AND U) / P(F)
//
// where F means the gate failed the artifact, and U means
// the gate was the *only* gate to fail (unique failure).
// High redundancy means the gate's failures are always also
// caught by at least one other gate.
//
// Returns 0 if the gate has never failed an artifact.
func (m *MetricsCollector) Redundancy(gateName string) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	var failures int       // P(F): cases where this gate failed
	var uniqueFailures int // P(F AND U): cases where ONLY this gate failed

	for _, batch := range m.cases {
		var targetFailed bool
		// Track DISTINCT other gates that failed in this case. Counting
		// raw results would let a single other gate emitting multiple
		// failing results in one batch register as several "other
		// failures"; uniqueness is a per-case, per-gate property, so
		// dedupe by gate name.
		otherFailed := make(map[string]bool)

		for _, r := range batch {
			if r.GateName == gateName {
				if !r.Passed {
					targetFailed = true
				}
			} else if !r.Passed {
				otherFailed[r.GateName] = true
			}
		}

		if targetFailed {
			failures++
			if len(otherFailed) == 0 {
				uniqueFailures++
			}
		}
	}

	if failures == 0 {
		return 0
	}

	return 1.0 - float64(uniqueFailures)/float64(failures)
}

// Reset clears all recorded data so the collector can be reused.
func (m *MetricsCollector) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cases = nil
}
