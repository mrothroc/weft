package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/designtransition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

// requiredDesignSections lists the sections that every design document must contain.
// Content uses XML-like section tags: <section_name>...</section_name>
// Single-sourced from sharedhandlers/designs per the R3 E3 design-section adjudication (PR #616).
var requiredDesignSections = shareddesigns.RequiredSections()

// validateDesignContent checks that content contains all required section tags.
func validateDesignContent(content string) error {
	for _, section := range requiredDesignSections {
		open := "<" + section + ">"
		close := "</" + section + ">"
		if !strings.Contains(content, open) || !strings.Contains(content, close) {
			return fmt.Errorf("missing required section <%s>: %w", section, model.ErrInvalid)
		}
	}
	return nil
}

// DesignService provides business logic for design operations.
// It owns validation and delegates persistence to the store.
//
// When a TaskLifecyclePort is provided (via functional options),
// the service auto-transitions the associated task's status on design creation:
//   - needs_design -> design_ready (when a design is stored)
type DesignService struct {
	store                    storage.DesignStore
	reviewStore              storage.ReviewResultStore
	taskLifecyclePort        TaskLifecyclePort
	taskLifecyclePortFactory func(storage.Store) TaskLifecyclePort
}

// designTransactionStore is the optional storage port that lets Create commit
// the design row and its task transition in one transaction. The production
// SQLite store implements it; a store without it cannot offer atomicity.
type designTransactionStore interface {
	WithTx(ctx context.Context, fn func(storage.Store) error) error
}

// ambientWriteStore is implemented by a store handle that is already inside an
// open write transaction (the interchange importer builds its services over
// one). Create must add its design write and task transition to that
// surrounding transaction rather than open a nested one, which SQLite refuses.
type ambientWriteStore interface {
	InAmbientTransaction() bool
}

// DesignServiceOption configures optional dependencies for DesignService.
type DesignServiceOption func(*DesignService)

// TaskLifecyclePort is the narrow interface DesignService uses to delegate
// task lifecycle writes to TaskService. This keeps DesignService from directly
// mutating task storage and centralizes all lifecycle writes in TaskService.
type TaskLifecyclePort interface {
	GetTask(ctx context.Context, id string) (*model.Task, error)
	TransitionTask(ctx context.Context, id string, command TaskTransitionCommand) (*model.Task, error)
	TransitionTaskAndClearClaim(ctx context.Context, id string, command TaskClearClaimCommand) (*model.Task, error)
}

var _ TaskLifecyclePort = (*TaskService)(nil)

// WithTaskLifecyclePort injects the task lifecycle owner for auto-transitioning task status.
func WithTaskLifecyclePort(port TaskLifecyclePort) DesignServiceOption {
	return func(s *DesignService) {
		s.taskLifecyclePort = port
	}
}

// WithTaskLifecyclePortFactory injects a store-bound factory for the task
// lifecycle owner. Create calls it with the design transaction's store so the
// design row and its design_ready transition commit or roll back together.
// Production wiring must use this option: the factory rebuilds the lifecycle
// owner (including its policy reads) over the transaction, so no read escapes
// to the root store and deadlocks SQLite's single connection.
func WithTaskLifecyclePortFactory(factory func(storage.Store) TaskLifecyclePort) DesignServiceOption {
	return func(s *DesignService) {
		s.taskLifecyclePortFactory = factory
	}
}

// WithTaskStore injects the full store for auto-transitioning task status on
// design approval. The full storage.Store is required (not the narrow
// storage.TaskStore) because the auto-transition routes through the
// TaskService lifecycle path, which needs the lifecycle + audit ports wired —
// DepsFromFullStore assigns them statically, no runtime probing.
//
// Deprecated: production wiring should pass TaskService via WithTaskLifecyclePort.
func WithTaskStore(store storage.Store) DesignServiceOption {
	return func(s *DesignService) {
		if store == nil {
			s.taskLifecyclePort = nil
			return
		}
		s.taskLifecyclePort = NewTaskService(DepsFromFullStore(store))
	}
}

// WithStatusLogStore injects a StatusLogStore for audit logging auto-transitions.
//
// Deprecated: TaskService owns lifecycle audit logging through TaskLifecyclePort.
func WithStatusLogStore(_ storage.StatusLogStore) DesignServiceOption {
	return func(*DesignService) {}
}

// WithReviewResultStore injects a ReviewResultStore for design approval gates.
func WithReviewResultStore(rs storage.ReviewResultStore) DesignServiceOption {
	return func(s *DesignService) {
		s.reviewStore = rs
	}
}

// NewDesignService creates a new DesignService backed by the given store.
// Optional dependencies can be provided via functional options to enable
// automatic task status transitions through TaskLifecyclePort.
func NewDesignService(store storage.DesignStore, opts ...DesignServiceOption) *DesignService {
	svc := &DesignService{store: store}
	if reviewStore, ok := store.(storage.ReviewResultStore); ok {
		svc.reviewStore = reviewStore
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// List returns designs matching the given filter.
func (s *DesignService) List(ctx context.Context, filter storage.DesignFilter) ([]model.Design, error) {
	return s.store.ListDesigns(ctx, filter)
}

// Get returns a single design by ID.
func (s *DesignService) Get(ctx context.Context, id string) (*model.Design, error) {
	return s.store.GetDesign(ctx, id)
}

// GetByTaskID returns the design associated with the given task ID.
func (s *DesignService) GetByTaskID(ctx context.Context, taskID string) (*model.Design, error) {
	return s.store.GetDesignByTaskID(ctx, taskID)
}

// ReviewResultStore returns the configured ReviewResultStore, or nil when no
// review store is wired.
func (s *DesignService) ReviewResultStore() storage.ReviewResultStore {
	return s.reviewStore
}

// autoTransitionTask transitions the associated task's status through TaskService.
// It silently skips a transition the active process does not allow, or when no
// task lifecycle port is configured.
func (s *DesignService) autoTransitionTask(ctx context.Context, taskID string, toStatus model.TaskStatus, reason string) error {
	return s.autoTransitionTaskWithPort(ctx, s.taskLifecyclePort, taskID, toStatus, reason)
}

func (s *DesignService) autoTransitionTaskWithPort(ctx context.Context, port TaskLifecyclePort, taskID string, toStatus model.TaskStatus, reason string) error {
	return s.transitionDesignTaskWithPort(ctx, port, taskID, toStatus, reason, nil)
}

func (s *DesignService) transitionDesignTask(ctx context.Context, taskID string, toStatus model.TaskStatus, reason string, report func(from, to model.TaskStatus)) error {
	return s.transitionDesignTaskWithPort(ctx, s.taskLifecyclePort, taskID, toStatus, reason, report)
}

func (s *DesignService) transitionDesignTaskWithPort(ctx context.Context, port TaskLifecyclePort, taskID string, toStatus model.TaskStatus, reason string, report func(from, to model.TaskStatus)) error {
	if port == nil {
		return nil
	}
	transition := func(current *model.Task, target model.TaskStatus) error {
		command := TaskTransitionCommand{Status: target, Reason: reason, ChangedBy: model.SystemAgentID}
		if report != nil {
			if current.Status == target {
				return nil
			}
			// Fence the observed source status against concurrent task writes.
			command.ExpectedUpdatedAt = &current.UpdatedAt
		}
		updated, err := port.TransitionTask(ctx, taskID, command)
		if report != nil && err == nil && updated != nil && updated.Status != current.Status {
			report(current.Status, updated.Status)
		}
		return ignoreInvalidTransition(err)
	}
	task, err := port.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task.Status == model.TaskStatusClaimed && toStatus == model.TaskStatusDesignReady {
		if err := transition(task, model.TaskStatusNeedsDesign); err != nil {
			return err
		}
		task, err = port.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		if task.Status != model.TaskStatusNeedsDesign {
			// TERMINATION GUARD: the claim-return hop was refused or silently
			// skipped. Re-evaluating the same claimed -> design_ready condition
			// would recurse forever on a process without that edge.
			return nil
		}
	}

	// CLAIM CONTINUITY (ADR 0001, decision 1). Design and implementation are ONE
	// work session, so the author's claim must SURVIVE the design path rather
	// than being released and re-acquired.
	//
	// This branch used to call TransitionAndClearClaim whenever the task was
	// claimed or in_progress, which meant the system itself dropped the author's
	// claim partway through `designs store`:
	//
	//	needs_design -> claimed                  by agent-A  (task claimed)
	//	claimed      -> needs_design             by system   (design stored)  <- claim cleared here
	//	needs_design -> design_ready             by system   (design stored)
	//	design_ready -> ready_for_implementation by system   (design review approved)
	//
	// The task then sat at ready_for_implementation owned by nobody, which is
	// exactly the seam a fresh agent walks through to implement a design it
	// never wrote. Preserving the claim is the SUBTRACTIVE fix: with no handoff
	// there is nothing to police on the common path.
	//
	// TransitionTask (unlike TransitionTaskAndClearClaim) leaves claimed_by untouched —
	// applyClaimantLifecyclePatch only WRITES a claimant, and only when the
	// target state is claimed/in_progress — so dropping the branch is all that
	// is required. The lifecycle CHECK constraints bind only claimed,
	// in_progress and completed, so a claimant surviving into needs_design /
	// design_ready / ready_for_implementation violates no invariant.
	//
	// A genuine handoff (the author crashed, timed out, or was reassigned) is
	// still possible, but it must now be an explicit audited waiver rather than
	// a silent re-claim — which is the whole point.
	return transition(task, toStatus)
}

func ignoreInvalidTransition(err error) error {
	if errors.Is(err, model.ErrInvalid) {
		return nil
	}
	return err
}

// TransitionTaskPath applies an opaque status path supplied by a plugin-owned
// runtime after a related workflow event.
func (s *DesignService) TransitionTaskPath(ctx context.Context, taskID, reason string, statusPath ...string) error {
	return s.transitionTaskPath(ctx, taskID, reason, statusPath, nil)
}

// TransitionTaskPathReporting applies a status path and reports the committed
// edges in write order, including any edges written before a later error.
func (s *DesignService) TransitionTaskPathReporting(ctx context.Context, taskID, reason string, statusPath ...string) (string, error) {
	var edges []string
	err := s.transitionTaskPath(ctx, taskID, reason, statusPath, func(from, to model.TaskStatus) {
		edges = append(edges, string(from)+" -> "+string(to))
	})
	return strings.Join(edges, ", "), err
}

func (s *DesignService) transitionTaskPath(ctx context.Context, taskID, reason string, statusPath []string, report func(from, to model.TaskStatus)) error {
	for _, status := range statusPath {
		if strings.TrimSpace(status) == "" {
			continue
		}
		if err := s.transitionDesignTask(ctx, taskID, model.TaskStatus(status), reason, report); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCreate checks create input without persisting a design.
// Returns model.ErrInvalid if task_id or content is empty.
// Decision 43dde650-ea52-497c-b053-f975f2a3938a: required-section
// completeness is enforced by the design review gate, not at create time.
func (s *DesignService) ValidateCreate(_ context.Context, p model.CreateDesign) error {
	if p.TaskID == "" {
		return fmt.Errorf("task_id is required: %w", model.ErrInvalid)
	}
	if p.Content == "" {
		return fmt.Errorf("content is required: %w", model.ErrInvalid)
	}
	return nil
}

// Create validates required identity/content fields and creates a new design.
// Decision 43dde650-ea52-497c-b053-f975f2a3938a: required-section
// completeness is enforced later by the design review gate.
//
// When a task lifecycle owner is configured and the store supports
// transactions, the design row and the design_ready transition are written in
// ONE transaction: a refused transition returns its error and rolls the design
// back with it, so there is never an orphan design nor a compensating delete.
// The process-disallowed ErrInvalid hop is still swallowed inside the
// transition helper: an edge the active process does not declare is skipped
// deliberately, and the design still commits.
func (s *DesignService) Create(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	if err := s.ValidateCreate(ctx, p); err != nil {
		return nil, err
	}
	if s.taskLifecyclePort == nil && s.taskLifecyclePortFactory == nil {
		// No lifecycle owner is configured: there is no transition to
		// coordinate with, so the design is its own commit.
		return s.store.CreateDesign(ctx, p)
	}
	txStore, ok := s.store.(designTransactionStore)
	if !ok {
		// Fail closed rather than degrade to a create-then-transition path that
		// can leave a design whose task never received the matching edge.
		return nil, fmt.Errorf("refusing design create: storage %T does not support the transaction needed to commit the design with its task transition: %w", s.store, model.ErrServiceUnavailable)
	}
	if ambient, ok := s.store.(ambientWriteStore); ok && ambient.InAmbientTransaction() {
		// The store is already the surrounding transaction (the interchange
		// importer builds its services over one). Join it directly.
		full, ok := s.store.(storage.Store)
		if !ok {
			return nil, fmt.Errorf("refusing design create: ambient transaction store %T is not a full store: %w", s.store, model.ErrServiceUnavailable)
		}
		return s.createInTransaction(ctx, full, p)
	}
	var design *model.Design
	err := txStore.WithTx(ctx, func(tx storage.Store) error {
		var err error
		design, err = s.createInTransaction(ctx, tx, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return design, nil
}

// createInTransaction writes the design and its design_ready transition on the
// given transaction's store, using a lifecycle port bound to the same store.
func (s *DesignService) createInTransaction(ctx context.Context, tx storage.Store, p model.CreateDesign) (*model.Design, error) {
	port := s.lifecyclePortForTx(tx)
	if port == nil {
		return nil, fmt.Errorf("refusing design create: no task lifecycle port is bound to the design transaction: %w", model.ErrServiceUnavailable)
	}
	design, err := tx.CreateDesign(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := s.autoTransitionTaskWithPort(ctx, port, p.TaskID, model.TaskStatusDesignReady, "design stored"); err != nil {
		return nil, err
	}
	return design, nil
}

// lifecyclePortForTx returns a TaskLifecyclePort bound to the given
// transaction. The explicit factory wins; otherwise a TaskService port rebinds
// itself through InTransaction and then bindAdmittedPolicies, which rebuilds
// its precondition/policy evaluators over the transaction (InTransaction alone
// leaves them on the root store, whose read deadlocks the held connection).
// Any other port cannot join the transaction, so nil is returned and Create
// fails closed.
func (s *DesignService) lifecyclePortForTx(tx storage.Store) TaskLifecyclePort {
	if s.taskLifecyclePortFactory != nil {
		return s.taskLifecyclePortFactory(tx)
	}
	if binder, ok := s.taskLifecyclePort.(interface {
		InTransaction(storage.Store) *TaskService
	}); ok {
		return binder.InTransaction(tx).bindAdmittedPolicies()
	}
	return nil
}

// ValidateUpdate checks update input without persisting a design. Status
// changes are validated against the bundled design lifecycle YAML, including
// edge legality and any bound transition gates.
func (s *DesignService) ValidateUpdate(ctx context.Context, id string, p model.UpdateDesign) error {
	_, err := s.validateUpdate(ctx, id, p)
	return err
}

func (s *DesignService) validateUpdate(ctx context.Context, id string, p model.UpdateDesign) (model.UpdateDesign, error) {
	if p.Status != nil && *p.Status == string(model.DesignStatusApproved) {
		return p, fmt.Errorf("direct design approval requires the audited operator command. %s: %w", designapproval.Guidance("<task-id>", id), model.ErrInvalid)
	}
	if p.Approver != nil {
		return p, fmt.Errorf("approver is only accepted by the audited operator command: %w", model.ErrInvalid)
	}
	if p.Status != nil {
		def, sm, err := designtransition.Lifecycle()
		if err != nil {
			return p, fmt.Errorf("load design lifecycle: %w", err)
		}
		if !model.IsDesignStatus(*p.Status) {
			return p, fmt.Errorf("invalid status %q (must be one of %q): %w", *p.Status, model.DesignStatuses(), model.ErrInvalid)
		}
		current, err := s.store.GetDesign(ctx, id)
		if err != nil {
			return p, err
		}
		if !model.IsDesignStatus(current.Status) {
			return p, fmt.Errorf("design %s has unknown current status %q for lifecycle %q: %w", current.ID, current.Status, def.Name, model.ErrInvalid)
		}
		if *p.Status != current.Status {
			if !sm.IsLegalTransition(current.Status, *p.Status) {
				return p, fmt.Errorf("cannot transition from %q to %q: %w", current.Status, *p.Status, model.ErrInvalid)
			}
			if err := s.runTransition(ctx, current, *p.Status); err != nil {
				return p, err
			}
		}
	}
	if p.Content != nil {
		// Intentional asymmetry with ValidateCreate (decision
		// 43dde650-ea52-497c-b053-f975f2a3938a): create defers required-section
		// completeness to the design review gate so a missing-section design can
		// be created and reviewed, but an explicit content REPLACEMENT must not
		// silently downgrade an already-complete design below the section
		// contract — so the update path keeps validating section completeness.
		if err := validateDesignContent(*p.Content); err != nil {
			return p, err
		}
	}
	return p, nil
}

// Update validates input and applies a partial update to a design.
// Status changes are validated against the bundled design lifecycle YAML,
// including edge legality and any bound transition gates.
func (s *DesignService) Update(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error) {
	p, err := s.validateUpdate(ctx, id, p)
	if err != nil {
		return nil, err
	}
	return s.store.UpdateDesign(ctx, id, p)
}

// Delete removes a design by ID.
func (s *DesignService) Delete(ctx context.Context, id string) error {
	return s.store.DeleteDesign(ctx, id)
}

// runTransition maps the shared design-transition runner's refusals onto the
// service's error vocabulary.
func (s *DesignService) runTransition(ctx context.Context, current *model.Design, newStatus string) error {
	err := designtransition.Run(ctx, s.approvalPorts(), current, newStatus)
	var blocked *designtransition.Blocked
	if errors.As(err, &blocked) {
		return fmt.Errorf("GATE_BLOCKED: %s: %w", blocked.Error(), model.ErrInvalid)
	}
	return err
}

func (s *DesignService) approvalPorts() designapproval.Ports {
	attestations, _ := s.store.(storage.DesignAttestationReader)
	grandfathers, _ := s.store.(storage.DesignApprovalGrandfatherReader)
	overrides, _ := s.store.(storage.DesignOperatorOverrideReader)
	return designapproval.Ports{Designs: s.store, Reviews: s.reviewStore, Attestations: attestations, Grandfathers: grandfathers, Overrides: overrides}
}
