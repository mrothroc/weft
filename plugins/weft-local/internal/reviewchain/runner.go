package reviewchain

import (
	"context"
	"fmt"
	"strings"

	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// Port is one reviewer implementation. Production supplies the static adapter
// and, in part 2b/3, the command and attest ports.
type Port interface {
	Review(ctx context.Context, spec ReviewerSpec, req reviewer.Request, files []codegate.CodeFile) reviewer.Outcome
}

// Binder resolves a policy entry to the request reviewer identity. Production
// binds static and attest to the active weft-local gates tuple and command to
// the policy provider; tests supply a fake.
type Binder func(spec ReviewerSpec) (reviewer.Reviewer, error)

// ReplaySource is the seam for reusing a stored verdict for an unchanged
// request. Part 2b supplies a storage-backed implementation; this step leaves
// it nil, so the port is always invoked.
type ReplaySource interface {
	Lookup(req reviewer.Request) (reviewer.Outcome, bool, error)
}

// StopReason explains why the serial chain stopped.
type StopReason string

const (
	StopCompleted          StopReason = "completed"
	StopRefused            StopReason = "refused"
	StopVeto               StopReason = "veto"
	StopPendingAttestation StopReason = "pending_attestation"
	StopInability          StopReason = "inability"
)

// StepResult is one reviewer's result in policy order.
type StepResult struct {
	ReviewerID string
	Kind       string
	Outcome    reviewer.Outcome
}

// RunResult is the ordered chain result. It is not a release judgment.
type RunResult struct {
	Steps []StepResult
	Stop  StopReason
}

// Runner runs reviewers in policy order and stops at the first refusal, veto,
// pending attestation or inability. It never judges a release and never writes
// storage.
type Runner struct {
	Bind   Binder
	Ports  map[string]Port
	Replay ReplaySource
	// Publish makes each fresh outcome durable before the next reviewer runs.
	Publish func(reviewer.Request, reviewer.Outcome) error
}

// Run evaluates the chain for one release scope. A no-verdict is retryable and
// never counts as approve or reject.
func (r *Runner) Run(ctx context.Context, policy Policy, scope ReleaseScope, files []codegate.CodeFile) (RunResult, error) {
	var result RunResult
	if r.Bind == nil {
		return result, fmt.Errorf("reviewchain: no reviewer binder configured")
	}
	for _, spec := range policy.Reviewers {
		identity, err := r.Bind(spec)
		if err != nil {
			return result, fmt.Errorf("reviewchain: bind reviewer %q: %w", spec.ID, err)
		}
		request, err := BuildRequest(scope, identity)
		if err != nil {
			return result, fmt.Errorf("reviewchain: build request for %q: %w", spec.ID, err)
		}
		outcome, replayed, err := r.recorded(request)
		if err != nil {
			return result, err
		}
		if !replayed {
			if spec.Kind == KindAttest {
				result.Steps = append(result.Steps, StepResult{
					ReviewerID: spec.ID,
					Kind:       spec.Kind,
					Outcome:    reviewer.Outcome{Reason: "awaiting attestation"},
				})
				result.Stop = StopPendingAttestation
				return result, nil
			}
			port := r.Ports[spec.Kind]
			if port == nil {
				return result, fmt.Errorf("reviewchain: no port for reviewer kind %q", spec.Kind)
			}
			outcome = port.Review(ctx, spec, request, files)
			if r.Publish != nil {
				if err := r.Publish(request, outcome); err != nil {
					return result, err
				}
			}
		}
		result.Steps = append(result.Steps, StepResult{ReviewerID: spec.ID, Kind: spec.Kind, Outcome: outcome})
		switch {
		case outcome.Verdict == nil:
			result.Stop = StopInability
			return result, nil
		case hasBlockingFinding(outcome.Verdict.Findings):
			result.Stop = StopVeto
			return result, nil
		case outcome.Verdict.Disposition == reviewer.NeedsRevision || outcome.Verdict.Disposition == reviewer.Rejected:
			result.Stop = StopRefused
			return result, nil
		}
	}
	result.Stop = StopCompleted
	return result, nil
}

func (r *Runner) recorded(request reviewer.Request) (reviewer.Outcome, bool, error) {
	if r.Replay == nil {
		return reviewer.Outcome{}, false, nil
	}
	outcome, ok, err := r.Replay.Lookup(request)
	if err != nil {
		return reviewer.Outcome{}, false, fmt.Errorf("reviewchain: replay lookup: %w", err)
	}
	return outcome, ok, nil
}

// hasBlockingFinding is the HIGH/CRITICAL veto. Severity is normalized so a
// local adapter cannot slip a veto past the exact-case comparison.
func hasBlockingFinding(findings []reviewer.Finding) bool {
	for _, finding := range findings {
		switch strings.ToUpper(strings.TrimSpace(finding.Severity)) {
		case "CRITICAL", "HIGH":
			return true
		}
	}
	return false
}
