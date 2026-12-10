package executor

import (
	"context"
	"errors"
	"fmt"
)

const effectRefChangeLimit = 64

// Attribution is object association, not identification of the remote writer.
// All deltas are judged before diagnostic examples are capped.
func (r *effectGraphReader) attribute(ctx context.Context, root string, m *effectManifest, changes []ExternalRefChange) ([]ExternalRefChange, int, int) {
	r.unattributedChanges, r.unknownChanges = nil, nil
	r.attributionErrors = nil
	r.hasNonAbsentUnknown = false
	novel, tips := effectIDSet(m.Novel), effectIDSet(m.Tips)
	held := effectIDSet(m.Baseline)
	for id := range novel {
		held[id] = true
	}
	if (m.Incomplete || r.unverifiedCensus) && len(changes) > 0 {
		r.incomplete = true
	}
	branch := "refs/heads/" + m.Branch
	var associated []ExternalRefChange
	ignored, unknown := 0, 0
	for _, change := range changes {
		matched := change.Ref == branch || tips[change.After] || (tips[change.Before] && change.After == "")
		if !r.unverifiedCensus {
			matched = matched || movedFromTip(change, tips, held) || novel[change.Before] || novel[change.After]
		}
		incomplete := r.unverifiedCensus
		var deadline error
		var changeErrs []error
		if !matched && !incomplete {
			// Stop at the first matching closure. An unreadable graph makes the
			// observation incomplete only when no closure attributes the change.
			for _, oid := range []string{change.Before, change.After} {
				if matched {
					break
				}
				if oid == "" {
					continue
				}
				ids, err := r.targetClosure(ctx, root, change.Destination, oid, m.Format)
				if err != nil {
					incomplete = true
					changeErrs = append(changeErrs, err)
					if deadline == nil && errors.Is(err, context.DeadlineExceeded) {
						deadline = err
					}
					continue
				}
				for _, id := range ids {
					if novel[id] {
						matched = true
						break
					}
				}
			}
			if matched {
				incomplete = false
				changeErrs = nil
			} else if incomplete {
				r.incomplete = true
			}
		}
		if matched {
			if len(associated) < effectRefChangeLimit {
				associated = append(associated, change)
			}
		} else if incomplete || m.Incomplete {
			unknown++
			if r.graphDeadline == nil {
				r.graphDeadline = deadline
			}
			if m.Incomplete || r.unverifiedCensus || len(changeErrs) == 0 {
				r.hasNonAbsentUnknown = true
			}
			for _, err := range changeErrs {
				var absent *EffectCommitTargetAbsentError
				if !errors.As(err, &absent) || errors.Is(err, context.DeadlineExceeded) {
					r.hasNonAbsentUnknown = true
				}
				r.attributionErrors = append(r.attributionErrors, err)
			}
			if len(r.unknownChanges) < effectRefChangeLimit {
				r.unknownChanges = append(r.unknownChanges, change)
			}
		} else {
			ignored++
			if len(r.unattributedChanges) < effectRefChangeLimit {
				r.unattributedChanges = append(r.unattributedChanges, change)
			}
		}
	}
	return associated, ignored, unknown
}

func (r *effectGraphReader) attributionErr() error {
	return errors.Join(r.attributionErrors...)
}

func (r *effectGraphReader) onlyAbsentTargetUnknown() bool {
	return len(r.attributionErrors) > 0 && !r.hasNonAbsentUnknown && !r.unverifiedCensus
}

type effectGraphResult struct {
	ids []string
	err error
}

func (r *effectGraphReader) targetClosure(ctx context.Context, root, destination, oid, format string) ([]string, error) {
	key := effectDigest([]string{root, destination, oid, format})
	if cached, ok := r.graphs[key]; ok {
		return cached.ids, cached.err
	}
	if r.graphs == nil {
		r.graphs = make(map[string]effectGraphResult)
	}
	bounded, cancel := context.WithTimeout(ctx, effectOptions(ctx).EndpointTimeout)
	defer cancel()
	ids, err := r.resolveClosure(bounded, root, destination, oid, format)
	r.graphs[key] = effectGraphResult{ids, err}
	return ids, err
}

func (r *effectGraphReader) resolveClosure(ctx context.Context, root, destination, oid, format string) ([]string, error) {
	ids, err := r.closure(ctx, root, oid, format)
	if err == nil {
		return ids, nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, effectTimedRead(ctx, "target_closure", errors.Join(err, ctx.Err()))
	}
	for _, endpoint := range r.snapshot.destinations {
		if effectDigest(endpoint) != destination {
			continue
		}
		if local := localEffectDestination(endpoint); local != "" {
			ids, localErr := r.closure(ctx, local, oid, format)
			if localErr == nil {
				return ids, nil
			}
			if errors.Is(localErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, effectTimedRead(ctx, "target_closure", errors.Join(localErr, ctx.Err()))
			}
			if probeErr := r.verifyAbsentTarget(ctx, local, oid, format, localErr); probeErr != nil {
				if errors.Is(probeErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return nil, effectTimedRead(ctx, "target_closure", errors.Join(probeErr, ctx.Err()))
				}
				return nil, effectTimedRead(ctx, "target_closure", fmt.Errorf("complete attribution graph unavailable: %w", probeErr))
			}
			return nil, effectTimedRead(ctx, "target_closure", localErr)
		}
	}
	if probeErr := r.verifyAbsentTarget(ctx, root, oid, format, err); probeErr != nil {
		if errors.Is(probeErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, effectTimedRead(ctx, "target_closure", errors.Join(probeErr, ctx.Err()))
		}
		return nil, effectTimedRead(ctx, "target_closure", fmt.Errorf("complete attribution graph unavailable: %w", probeErr))
	}
	return nil, errors.New("complete attribution graph unavailable")
}

// movedFromTip associates a change away from an observed tip only when the run
// could have written its new value. A push transfers objects the pushing store
// holds, so a run-authored rewrite or rewind lands on a held object and a
// deletion lands on nothing; both stay the run's. A new value the run's store
// does not hold was written elsewhere: the lease branch starts at the base
// commit, so a foreign advance of the base branch must not count by its old
// value alone. The closure check still associates it if its history contains a
// run-created object.
func movedFromTip(change ExternalRefChange, tips, held map[string]bool) bool {
	return tips[change.Before] && (change.After == "" || held[change.After])
}
