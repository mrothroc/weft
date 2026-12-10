package service

import (
	"context"
	"fmt"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/serviceapi"
)

type PrimerRef = serviceapi.PrimerRef
type PrerequisiteResult = serviceapi.PrerequisiteResult
type PrerequisitePolicy = serviceapi.PrerequisitePolicy

// executorActionDesign is the SDLC executor-action vocabulary for work that
// produces a design. The policy deliberately does not infer that work from a
// state name: the governing process definition declares the executor's job.
const executorActionDesign = "design"

// WithPrerequisitePolicy sets the prerequisite policy collaborator on a
// TaskService.
func WithPrerequisitePolicy(p PrerequisitePolicy) TaskServiceOption {
	return func(s *TaskService) { s.deps.Process.PrerequisitePolicy = p }
}

// ProcessDefinitionLookup resolves the process definition governing a task.
type ProcessDefinitionLookup interface {
	ProcessDefinitionForTask(ctx context.Context, task *model.Task) (*coreprocess.ProcessDefinition, error)
}

// SDLCPrerequisitePolicy is the SDLC workflow's PrerequisitePolicy
// implementation. A state whose declared executor_action is "design" requires
// an approved "design" primer for provenance. Claimable design states may begin
// so the executor can produce that primer; non-claimable design states remain
// blocked. MayBegin answers whether work may start now, while RequiredPrimers
// independently records which primer kinds the task must eventually satisfy.
// The SDLC vocabulary ("design", "approved") lives ENTIRELY in this file —
// core sees only generic PrimerRef strings.
//
// Process-definition resolution fails closed. When no lookup is wired, lookup
// fails, or it returns nil, needs_design preserves the legacy block and primer
// requirement exactly. That fallback protects store-less and degraded callers
// without guessing claimability from a state name.
//
// Future SDLC task classes (spike-required, RFC-required) can be added here
// without changing PrerequisitePolicy. A non-SDLC plugin would
// ship its own PrerequisitePolicy implementation using its own vocabulary.
//
// The sharedtasks adapter runs PrerequisiteCheck before any legacy
// DesignCheck hook so its structured rejection wins when both policies would
// block. This policy owns the SDLC prerequisite decision.
//
// Store-less contract: a policy constructed without
// WithPrerequisiteReleaseStore is a design-primer-only policy. It
// intentionally skips the release-in-progress check and allows
// release-bound tasks through. Production enforces release-in-progress via
// the store-backed protocol prerequisite policy
// (internal/app/app_services.go -> internal/pluginruntime.NewProtocolPrerequisitePolicy
// with WithPrerequisiteReleaseStore wired at bootstrap.go and
// pluginserver/bridge_daemon_dispatch_mcp.go) and via process preconditions
// in internal/runtimeinit/preconditions.go. Decision:
// cfce38b2-61d5-4856-b9d1-fdd8aabd09dd.
type SDLCPrerequisitePolicy struct {
	releaseStore       taskpolicy.ReleaseGetter
	processDefinitions ProcessDefinitionLookup
}

func WithPrerequisiteReleaseStore(store taskpolicy.ReleaseGetter) func(*SDLCPrerequisitePolicy) {
	return func(p *SDLCPrerequisitePolicy) { p.releaseStore = store }
}

// WithPrerequisiteProcessDefinitions sets the process-definition collaborator
// used to distinguish claimable design work from implementation work.
func WithPrerequisiteProcessDefinitions(l ProcessDefinitionLookup) func(*SDLCPrerequisitePolicy) {
	return func(p *SDLCPrerequisitePolicy) { p.processDefinitions = l }
}

// NewSDLCPrerequisitePolicy constructs the SDLC prerequisite policy.
//
// Without WithPrerequisiteReleaseStore, the returned policy is
// design-primer-only and intentionally skips release-in-progress checks; see
// SDLCPrerequisitePolicy for the production enforcement paths and decision
// cfce38b2-61d5-4856-b9d1-fdd8aabd09dd.
func NewSDLCPrerequisitePolicy(opts ...func(*SDLCPrerequisitePolicy)) *SDLCPrerequisitePolicy {
	p := &SDLCPrerequisitePolicy{}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Compile-time guard: SDLCPrerequisitePolicy satisfies the core interface.
// If a future contributor renames a method or shifts a parameter type,
// this fails to compile rather than silently dropping the policy at
// runtime.
var _ PrerequisitePolicy = (*SDLCPrerequisitePolicy)(nil)

// CheckPrerequisites implements PrerequisitePolicy for the SDLC
// workflow. The governing process definition maps task status to admission and
// primer requirements as follows:
//
//   - claimable executor_action=design: allowed; approved design primer required
//   - non-claimable executor_action=design: blocked; approved design primer required
//   - anything else: allowed; no design primer required
//
// MayBegin and RequiredPrimers answer different questions: design work may
// begin before its required primer exists, but the requirement remains in the
// result so callers can render the unsatisfied prerequisite in operator
// diagnostics without inventing a second lifecycle policy.
// If definition resolution is unavailable or fails, needs_design fails closed
// with the legacy blocked result; resolution errors never escape this policy.
//
// force=true (CLI --force) bypasses the policy entirely with MayBegin=true.
//
// Store-less CheckPrerequisites is design-primer-only: when releaseStore is
// nil it intentionally skips release-in-progress enforcement. Production
// reaches this method with a store-backed policy and also enforces release
// state through internal/runtimeinit/preconditions.go. Decision:
// cfce38b2-61d5-4856-b9d1-fdd8aabd09dd.
func (p *SDLCPrerequisitePolicy) CheckPrerequisites(ctx context.Context, task *model.Task, force bool) (PrerequisiteResult, error) {
	// Guard against a nil task before any field access below dereferences
	// task.Status / task.ReleaseID. A nil task is a caller contract violation,
	// surfaced as an invalid-argument error rather than a silent allow.
	if task == nil {
		return PrerequisiteResult{}, fmt.Errorf("CheckPrerequisites: nil task: %w", model.ErrInvalid)
	}
	if force {
		return PrerequisiteResult{MayBegin: true}, nil
	}

	var requiredPrimers []PrimerRef
	definitionAvailable := false
	var definition *coreprocess.ProcessDefinition
	if p.processDefinitions != nil {
		var err error
		definition, err = p.processDefinitions.ProcessDefinitionForTask(ctx, task)
		definitionAvailable = err == nil && definition != nil
	}

	if !definitionAvailable {
		// Degraded callers cannot prove that needs_design is claimable design
		// work, so preserve the legacy admission decision and diagnostic exactly.
		if task.Status == model.TaskStatusNeedsDesign {
			return approvedDesignBlockedResult(task), nil
		}
	} else if state, ok := definition.States[string(task.Status)]; ok && state.ExecutorAction == executorActionDesign {
		requiredPrimers = []PrimerRef{{Type: "design", State: "approved"}}
		if !state.Claimable {
			return approvedDesignBlockedResult(task), nil
		}
	}

	// A task bound to a release must run against an in-progress release - but
	// only when this policy was wired with a release store. The store-less
	// SDLCPrerequisitePolicy is a design-primer-only policy (see the
	// constructor doc) and intentionally skips the release-in-progress check,
	// allowing the task through. This is safe because production enforces
	// release-in-progress via the store-backed protocol prerequisite policy
	// and via process preconditions; the only store-less construction sites
	// (the public proxy and runtimeinit provenance derivation) never carry a
	// non-empty task.ReleaseID and so never reach this branch anyway.
	// Decision: cfce38b2-61d5-4856-b9d1-fdd8aabd09dd.
	if task.ReleaseID != "" && p.releaseStore != nil {
		if err := taskpolicy.RequireReleaseAdmission(ctx, task, p.releaseStore); err != nil {
			return PrerequisiteResult{
				MayBegin:        false,
				RequiredPrimers: requiredPrimers,
				Reason:          err.Error(),
				Refusal:         err,
			}, nil
		}
	}
	return PrerequisiteResult{MayBegin: true, RequiredPrimers: requiredPrimers}, nil
}

func approvedDesignBlockedResult(task *model.Task) PrerequisiteResult {
	return PrerequisiteResult{
		MayBegin:        false,
		RequiredPrimers: []PrimerRef{{Type: "design", State: "approved"}},
		Reason: fmt.Sprintf(
			"task %s requires approved design before implementation; current status is %s",
			task.ID, task.Status),
	}
}
