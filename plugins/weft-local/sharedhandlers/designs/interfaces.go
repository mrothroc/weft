package designs

import "context"

// DesignStore is the minimal persistence surface the shared handler
// depends on. Two methods only — read by task id (for adapter
// guidance-bridging round-trips), and persist a validated design.
// Adapters translate to/from their native row types; the handler
// reasons only in terms of the neutral Design + CreateParams.
//
// Local's storage.DesignStore (internal/storage/store.go) exposes
// CreateDesign(ctx, model.CreateDesign) -> (*model.Design, error)
// and GetDesignByTaskID. Cloud's storage.DesignStore exposes
// StoreDesignDocument(ctx, taskID, map[string]any) ->
// (*storage.DesignDocumentResult, error) and GetDesignDocument.
// Each adapter implements DesignStore over its native surface; the
// translation is pure type-shape (no business logic).
type DesignStore interface {
	// GetDesignByTaskID returns the design row associated with the
	// given task id (or nil + ErrNotFound when there is no design).
	// The handler does not currently call this on the Create path,
	// but the method is on the interface so the adapters share one
	// store contract and a future Update extraction can adopt it
	// without widening the interface.
	GetDesignByTaskID(ctx context.Context, taskID string) (*Design, error)

	// CreateDesign persists a fully-assembled canonical-envelope design. The
	// assembled content is the handler's output from section assembly + framing
	// strip; the store MUST persist it verbatim (no further mutation). Author may
	// be empty only for replay/import callers; ordinary callers are expected to
	// supply the identity they resolved. Returns the persisted row with ID +
	// UpdatedAt populated.
	//
	// A downstream consumer vendors this package and intentionally must adapt to this
	// signature when it next re-vendors. A compatibility shim would allow that
	// implementation to keep silently dropping authorship.
	CreateDesign(ctx context.Context, p StoreCreateParams) (*Design, error)
}

// FramingStripper scrubs embedded MCP tool-call framing from a single
// section value before it is wrapped in the canonical XML envelope.
// Local wires plugins/weft-local/internal/inputvalidator.StripFraming
// (which detects the harness framing patterns that bleed in when the
// MCP transport serialises a multi-section call); cloud wires
// NoopStripper because the cloud BFF receives normalized JSON that
// does not contain that framing.
//
// The interface is single-method so adapters can supply a closure or
// a struct without ceremony. Implementations MUST be deterministic
// (the same Input yields the same Cleaned + Stripped) and MUST NOT
// mutate the input. Best-effort logging on Stripped=true is the
// caller's responsibility.
type FramingStripper interface {
	Strip(input string) FramingResult
}

// NoopStripper returns the input unchanged. Used by cloud (and by
// unit tests that don't care about framing).
type NoopStripper struct{}

// Strip returns the input as Cleaned with Stripped=false.
func (NoopStripper) Strip(input string) FramingResult {
	return FramingResult{Cleaned: input, Stripped: false}
}

// StripperFunc adapts a plain function to the FramingStripper
// interface. Adapters wiring an existing function (e.g.
// inputvalidator.StripFraming wrapped to return FramingResult) use
// this to avoid declaring a struct.
type StripperFunc func(input string) FramingResult

// Strip delegates to f.
func (f StripperFunc) Strip(input string) FramingResult { return f(input) }

// DesignReader is the read-only design lookup surface
// ApplyReviewTransition needs. Both modes already satisfy this via
// the existing DesignStore interface (a DesignStore IS-A
// DesignReader); the interface is declared separately so adapters
// that only want to wire the review-transition path can supply a
// narrower implementation. The handler accepts a DesignReader so
// future Update extractions can adopt the same read surface without
// the wider DesignStore.
//
// Closes the earlier design question: which abstraction lets us
// share the design->task sequencing without dragging gate logic
// into pkg/handlers. The answer: DI a DesignStatusUpdater + a
// TaskTransitioner closure; the shared handler owns the sequencing.
type DesignReader interface {
	GetDesignByTaskID(ctx context.Context, taskID string) (*Design, error)
}

// DesignStatusUpdater is the design-side lifecycle write the handler
// fires AFTER deciding (from the review decision) that the design
// row's status must change. Adapters wrap their native design-status
// update path:
//
//   - weft-local: a closure that calls
//     internal/service.DesignService.Update with a Status pointer
//     and (for APPROVED) an Approver pointer.
//   - cloud plugin: a closure that calls the cloud design-status updater.
//
// fromStatus is provided for logging + audit clarity (cloud's
// existing log line records it). approver is empty for non-approval
// decisions and "system:review-service" for APPROVED. // purity-allow:forbidden-comment:audit-trail-identifier-string-shape-is-wire-format-consumed-by-plugins/weft-local/internal/shareddesigns/adapter_test.go:319-renaming-breaks-cross-repo-audit-log-contract
type DesignStatusUpdater interface {
	UpdateDesignStatus(ctx context.Context, taskID, fromStatus, toStatus, approver string) error
}

// TaskTransitioner is the task-side lifecycle write the handler fires
// AFTER (and only when) the design transition has not failed. By
// construction: the handler does not call this if
// the design updater returned an error.
//
// The handler passes the decision in upper case. The adapter maps it to
// a task status path and applies that path through its lifecycle service,
// which keeps the decision-to-status mapping in one place (the adapter);
// the shared handler decides only WHETHER the task side runs (gated on the
// design side), not WHICH status to use.
// Adapters that can report the written edges can also implement
// ReportingTaskTransitioner.
type TaskTransitioner interface {
	TransitionTaskAfterReview(ctx context.Context, taskID, decision string) error
}

// ReportingTaskTransitioner is an optional extension of TaskTransitioner.
// ApplyReviewTransition prefers the reporting method when available.
type ReportingTaskTransitioner interface {
	TaskTransitioner

	// TransitionTaskAfterReviewReporting returns the status edges written by
	// this call, in write order, using "from -> to" for each edge and ", "
	// between edges. Return an empty string when no edge was written and
	// include any committed edges even if a later write fails.
	TransitionTaskAfterReviewReporting(ctx context.Context, taskID, decision string) (transition string, err error)
}
