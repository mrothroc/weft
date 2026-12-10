// Package designs provides a shared designs-tool handler shared between
// weft-local and the cloud plugin. It follows an earlier investigation
// that proved the shared-handler pattern viable for the tasks tool, and a
// subsequent extension that proved the pattern extends to a second tool.
// The question this package answers:
//
//	Can the same shared-handler pattern close the NON-gate-coupled designs
//	divergences (specifically: 6-vs-3 required-section drift +
//	MCP framing strip in store/create) without dragging in the cross-service
//	TransitionTaskAfterReview gate logic that backs the review-transition
//	divergences?
//
// Verdict: yes for store/create — the pre-write validation is entirely
// pure-functional and independent of the gate. This package extracts:
//
//  1. Validator: required-section check over the canonical 6-section set.
//     Cloud previously enforced only 3 sections; adopting the 6-section
//     requirement closes the validation-drift half of the designs divergence.
//  2. FramingStripper: optional MCP tool-call framing scrub applied to
//     each assembled section. Local wires inputvalidator.StripFraming;
//     cloud wires the NoopStripper because the cloud BFF does not see
//     embedded harness framing the way the local MCP transport does.
//     (The strip is safe on raw text; cloud can adopt the local stripper
//     later without changing this package's surface.)
//  3. Handler.Create: validate -> persist via DesignStore. The post-write
//     auto-transition to design_ready is intentionally adapter-owned:
//     local applies it from runtime wiring after persistence, while cloud
//     can keep its own lifecycle semantics. The shared handler stops at
//     "design row persisted with valid content".
//
// What this package intentionally does NOT do (separately tracked):
//
//   - Review-transition: the
//     TransitionTaskAfterReview gate path crosses the design <-> task
//     service boundary and bundles a state-machine transition that the
//     Authorizer-pattern alone cannot express. Tackling it requires a
//     shared "design review transition" interface that pulls in the
//     transition-check closure the local sharedtasks adapter uses. That
//     refactor is the recommended follow-up when this package's verdict lands as PROCEED.
//   - Status polling: the cloud tracker requires a
//     session_id while local can list all tracker state. Tracker is a
//     separate construct from the design row; out of scope.
//
// This package intentionally lives under pkg/ (publishable, OSS-bound)
// so the cloud plugin can import it without dragging weft-local
// internals. All persistence-shaped types are defined here; adapters in
// each plugin translate to/from their native models. The structural
// pattern mirrors pkg/handlers/tasks exactly so a future contributor can
// read both packages side-by-side.
package designs
