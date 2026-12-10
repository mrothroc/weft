// Package shareddesigns wires the local DesignService internals into
// the pkg/handlers/designs shared handler so the local MCP path and
// the cloud MCP path are structurally identical by construction for
// the designs `create`/`store` operation, closing the
// validation-drift half of the designs shadow audit.
//
// The production local handler uses the shared create path for required fields,
// framing stripping, and persistence. It wires CreateFunc to DesignService.Create,
// which owns the post-write auto-transition to design_ready. The adapter also
// supports callers that apply decisions through the shared review pipeline.
//
// The structural pattern intentionally mirrors plugins/weft-local/
// internal/sharedtasks so a future contributor can read both packages
// side-by-side.
package shareddesigns

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/inputvalidator"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedadapter"
	"wefthq.dev/weft/plugins/weft-local/storage"

	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

// LocalDeps groups the concrete local stores the adapter translates
// into the shared-handler interfaces. Exactly one of DesignStore /
// CreateFunc must be provided:
//
//   - DesignStore: bypasses internal/service.DesignService and writes
//     directly via storage.DesignStore.CreateDesign. Used in unit
//     tests and other non-MCP callers that should not fire the
//     gate-coupled autoTransition.
//   - CreateFunc: closure that delegates to internal/service.
//     DesignService.Create (or any equivalent) so production wiring
//     can explicitly apply the post-write transition after persistence.
//
// CRITICAL: even when CreateFunc is wired, the shared handler still assembles
// the canonical envelope BEFORE calling the closure. Required-section
// completeness is enforced by the design review gate, not the create path.
type LocalDeps struct {
	DesignStore storage.DesignStore
	// CreateFunc, when non-nil, takes precedence over DesignStore on
	// the create path. Signature mirrors
	// internal/service.DesignService.Create so production wiring can
	// pass svc.Create directly. The handler still owns assembly +
	// validation; the closure receives the already-assembled
	// canonical envelope as model.CreateDesign.Content.
	CreateFunc func(ctx context.Context, p model.CreateDesign) (*model.Design, error)
	// GetByTaskIDFunc is the read-by-task closure the shared handler's
	// ApplyReviewTransition path uses to look up the current design
	// row. Production wires svc.GetByTaskID (which routes through the
	// same storage path svc.Update does). When nil, the adapter falls
	// back to DesignStore.GetDesignByTaskID; when DesignStore is also
	// nil (CreateFunc-only wiring), the localStore returns an error
	// at call time — adapters that want the review-transition path
	// MUST wire one of (DesignStore, GetByTaskIDFunc).
	GetByTaskIDFunc func(ctx context.Context, taskID string) (*model.Design, error)
	// Stripper, when nil, defaults to InputValidatorStripper which
	// wraps inputvalidator.StripFraming — the same scrub the legacy
	// extractDesignContent path applies today. Cloud will wire
	// shared.NoopStripper because the cloud BFF does not see embedded
	// MCP framing.
	Stripper shared.FramingStripper

	// ---- review-transition closures --
	//
	// DesignStatusUpdateFunc and TaskTransitionPathFunc are the two
	// closures the shared handler's ApplyReviewTransition invokes after
	// the AI reviewer returns. The shared handler owns the SEQUENCING
	// (design transition first, task transition only if design did not
	// fail); these closures own the gate-coupled writes.
	//
	// Both are OPTIONAL and install NO default: New() wires
	// h.DesignUpdater / h.TaskTransitions only when the matching field
	// is non-nil. When a field is nil the shared handler skips that side
	// of ApplyReviewTransition cleanly (reporting the skip in the
	// result), so a caller that wants the design or task write MUST wire
	// the closure itself.
	//
	// DesignStatusUpdateFunc applies the design status update when provided.
	//
	// TaskTransitionPathFunc can be wired to
	// DesignService.TransitionTaskPathReporting. The adapter supplies the
	// target statuses for the review decision. The closure applies the path
	// through the task lifecycle service and returns the edges it wrote.
	DesignStatusUpdateFunc func(ctx context.Context, taskID, fromStatus, toStatus, approver string) error
	TaskTransitionPathFunc func(ctx context.Context, taskID, reason string, statusPath ...string) (string, error)
}

// New builds a shared-handler-backed adapter using local stores. The
// returned Handler is safe for concurrent use.
func New(d LocalDeps) *shared.Handler {
	if d.DesignStore == nil && d.CreateFunc == nil {
		// Defensive: at least one of DesignStore / CreateFunc must be
		// wired. Mirror the sharedtasks pattern of failing loud at
		// wire time rather than panicking on first request.
		panic("shareddesigns.New: one of DesignStore or CreateFunc is required")
	}
	stripper := d.Stripper
	if stripper == nil {
		stripper = InputValidatorStripper{}
	}
	store := &localStore{store: d.DesignStore, createFunc: d.CreateFunc, getByTaskIDFunc: d.GetByTaskIDFunc}
	h := &shared.Handler{
		Store:    store,
		Stripper: stripper,
		// The localStore satisfies DesignReader via its
		// GetDesignByTaskID method, so we can reuse it as the read
		// surface for ApplyReviewTransition. Adapters that only wire
		// the review path (no DesignStore at all) can pass a
		// dedicated reader by constructing the Handler directly; the
		// production local wiring always has both.
		DesignReader: store,
	}
	if d.DesignStatusUpdateFunc != nil {
		h.DesignUpdater = designStatusUpdaterFunc(d.DesignStatusUpdateFunc)
	}
	if d.TaskTransitionPathFunc != nil {
		h.TaskTransitions = taskTransitionerFunc(d.TaskTransitionPathFunc)
	}
	return h
}

// designStatusUpdaterFunc adapts a closure to the
// shared.DesignStatusUpdater interface so adapters can pass a function
// literal without declaring a struct.
type designStatusUpdaterFunc func(ctx context.Context, taskID, fromStatus, toStatus, approver string) error

// UpdateDesignStatus delegates to the wrapped function.
func (f designStatusUpdaterFunc) UpdateDesignStatus(ctx context.Context, taskID, fromStatus, toStatus, approver string) error {
	return f(ctx, taskID, fromStatus, toStatus, approver)
}

// taskTransitionerFunc adapts a task path writer to the shared review handler.
type taskTransitionerFunc func(ctx context.Context, taskID, reason string, statusPath ...string) (string, error)

func (f taskTransitionerFunc) TransitionTaskAfterReview(ctx context.Context, taskID, decision string) error {
	_, err := f.TransitionTaskAfterReviewReporting(ctx, taskID, decision)
	return err
}

func (f taskTransitionerFunc) TransitionTaskAfterReviewReporting(ctx context.Context, taskID, decision string) (string, error) {
	switch decision {
	case "APPROVED":
		return f(ctx, taskID, "design review approved", string(model.TaskStatusDesignReady), string(model.TaskStatusReadyForImplementation))
	case "NEEDS_REVISION":
		return f(ctx, taskID, "design review needs revision", string(model.TaskStatusNeedsDesign))
	default:
		return "", nil
	}
}

// InputValidatorStripper wraps plugins/weft-local/internal/inputvalidator
// StripFraming into the shared FramingStripper interface. This is the
// production stripper for local; cloud wires shared.NoopStripper.
type InputValidatorStripper struct{}

// Strip delegates to inputvalidator.StripFraming and translates the
// CleanResult into the neutral FramingResult.
func (InputValidatorStripper) Strip(input string) shared.FramingResult {
	res := inputvalidator.StripFraming(input)
	return shared.FramingResult{
		Cleaned:  res.Cleaned,
		Stripped: res.Stripped,
		Trigger:  res.Trigger,
	}
}

// ---- DesignStore adapter -----------------------------------------------

type localStore struct {
	store           storage.DesignStore
	createFunc      func(ctx context.Context, p model.CreateDesign) (*model.Design, error)
	getByTaskIDFunc func(ctx context.Context, taskID string) (*model.Design, error)
}

func (s *localStore) GetDesignByTaskID(ctx context.Context, taskID string) (*shared.Design, error) {
	// Production MCP wiring passes GetByTaskIDFunc (svc.GetByTaskID)
	// because the raw storage.DesignStore is not exposed at
	// runtime_services.go — only the DesignService. Prefer the closure
	// when wired; fall back to the direct store; surface a clear
	// error only when neither is available.
	if s.getByTaskIDFunc != nil {
		d, err := s.getByTaskIDFunc(ctx, taskID)
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		return fromModel(d), nil
	}
	if s.store == nil {
		return nil, fmt.Errorf("shareddesigns: GetDesignByTaskID requires DesignStore or GetByTaskIDFunc (neither wired): %w", shared.ErrInvalid)
	}
	d, err := s.store.GetDesignByTaskID(ctx, taskID)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return fromModel(d), nil
}

func (s *localStore) CreateDesign(ctx context.Context, p shared.StoreCreateParams) (*shared.Design, error) {
	params := model.CreateDesign{TaskID: p.TaskID, Content: p.AssembledContent, Author: p.Author}
	if s.createFunc != nil {
		// Production MCP path: delegate to svc.Create; the runtime
		// closure applies any post-create task transition explicitly.
		d, err := s.createFunc(ctx, params)
		if err != nil {
			return nil, wrapStorageErr(err)
		}
		return fromModel(d), nil
	}
	d, err := s.store.CreateDesign(ctx, params)
	if err != nil {
		return nil, wrapStorageErr(err)
	}
	return fromModel(d), nil
}

// fromModel converts a model.Design to the neutral shared.Design.
func fromModel(d *model.Design) *shared.Design {
	if d == nil {
		return nil
	}
	return &shared.Design{
		ID:        d.ID,
		TaskID:    d.TaskID,
		Status:    d.Status,
		Content:   d.Content,
		Author:    d.Author,
		CreatedAt: d.CreatedAt,
		UpdatedAt: d.UpdatedAt,
	}
}

var designSentinels = sharedadapter.Sentinels{
	NotFound:  shared.ErrNotFound,
	Conflict:  shared.ErrConflict,
	Invalid:   shared.ErrInvalid,
	Forbidden: shared.ErrForbidden,
}

// wrapStorageErr delegates internal/model sentinel translation to the
// shared adapter so callers can errors.Is-check domain shared sentinels.
func wrapStorageErr(err error) error {
	return sharedadapter.WrapModelErr(err, designSentinels)
}
