package daemonproto

import "wefthq.dev/weft/core/plugin/transport"

// The status-to-start-state ask: the host asks the plugin where a dispatched
// workflow should start, instead of inferring it from task.Status.
//
// WHY A DEDICATED METHOD (ADR 0015)
//
// Task status and process state are different namespaces. They coincide only
// for the bundled software-engineering process, whose states happen to be named
// after statuses. For any process whose vocabulary differs, the host's inference
// (name a state after the status, else the definition's initial state) is a
// guess about a relationship the host does not own. ADR 0014 recorded that; ADR
// 0015 moved the mapping to the plugin and made the host ask.
//
// WHY NOT A FIELD ON task_get
//
// Folding this into task_get would make every task read depend on the calling
// process's workflow resolution, and an older plugin would then fail the READ
// instead of only the new ask. A separate method means an older plugin degrades
// on exactly the new question and nothing else.
//
// ROLLOUT SHAPE: ASK PER DISPATCH, NO CACHING
//
// The workflow file is resolved at call time (ADR 0009), so the mapping is
// asked per dispatch rather than cached. ADR 0015 records that this was decided
// without a latency measurement.
//
// EMPTY VERSUS ABSENT (the fail-closed task depends on this)
//
// The status and recorded_state fields are POINTERS on purpose. For a string
// field, "absent" and "present but empty" are different wire bytes (`null` /
// omitted, versus `""`), and the three consumers of this method answer
// differently:
//
//   - status ABSENT  -> the request is malformed; the plugin has no status to
//     map and the host should not have sent this.
//   - status PRESENT, EMPTY -> a legitimate non-match: no status names a state.
//     ADR 0015 makes this `source=initial`, NOT an error.
//   - recorded_state ABSENT -> the enqueue path; there is no prior escalation
//     state to prefer.
//   - recorded_state PRESENT, EMPTY -> a redispatch whose stored state was
//     empty; it must not be treated as "no recorded state supplied".
//
// Collapsing those pairs would make the protocol unable to express the
// distinction the fail-closed work depends on.
const (
	// MethodWorkflowStartState asks the plugin for the start state of a
	// dispatched workflow. Declared here because core/plugin/daemonproto is
	// the single sanctioned declaration site for the daemon wire vocabulary
	// (guarded by lint-daemon-method-consts); the literal is pinned by
	// wire_pin_test.go, so changing it is a protocol change.
	MethodWorkflowStartState = "workflow_start_state"

	// AdhocEntryCapability opts a daemon owner into checking a fresh ad hoc
	// start against the effects of its own reservation before any claim.
	AdhocEntryCapability              = "daemon:adhoc-entry-v1"
	AdhocEntryVersion                 = 1
	WorkflowStartSourceProviderResume = "provider_resume"
	DeclineReasonEntryNotAdmitted     = "entry_not_admitted"
)

// WorkflowStartStateParams is the request. Both status and recorded_state are
// opaque strings: the host never learns status or state names from this call.
type WorkflowStartStateParams struct {
	StageRecoveryVersion int `json:"stage_recovery_version,omitempty"`
	// TaskID identifies the task being dispatched. REQUIRED.
	TaskID string `json:"task_id"`

	// Status is the task's current status, opaque to the host. REQUIRED on
	// every call the host makes. A pointer so ABSENT (null) and PRESENT BUT
	// EMPTY ("") remain distinguishable on the wire — see the package comment
	// above for what each means.
	Status *string `json:"status"`

	// RecordedState is the escalation's recorded workflow state, opaque. It is
	// OPTIONAL: omitted on the enqueue path, present on redispatch. A pointer
	// so PRESENT BUT EMPTY is distinguishable from ABSENT.
	RecordedState *string `json:"recorded_state,omitempty"`

	// Only fresh, full ad hoc runs ask for this check.
	AdhocEntryVersion int `json:"adhoc_entry_version,omitempty"`
}

// WorkflowStartStateResult is a MAPPED answer: the plugin resolved the task's
// workflow and chose a start state. The base fields are required, so an empty
// answer is still visibly a successful response rather than an absent one; the
// host refuses an empty StartState instead of guessing.
type WorkflowStartStateResult struct {
	StageRecoveryVersion int            `json:"stage_recovery_version,omitempty"`
	Recovery             *StageRecovery `json:"stage_recovery,omitempty"`
	// StartState is the state the workflow should start in. Opaque to the host.
	StartState string `json:"start_state"`

	// Source records WHY that state was chosen, so a caller can tell a
	// deliberate fallback from a match without parsing the state. It is one of
	// the WorkflowStartSource* values below. The host logs it and does NOT
	// branch on it.
	Source string `json:"source"`

	// ProcessName is the NAME of the definition the plugin actually mapped
	// against (ProcessDefinition.Name after the plugin's own loader ran). It is
	// a PLUGIN-owned fact on the RESULT, not host-supplied input, so the host
	// learns no status or state vocabulary from it and the plugin's resolution
	// stays the single authority on which workflow a task runs.
	//
	// The host compares it with the workflow it is enqueuing to prove the two
	// ends agree, and refuses when they do not or when this is empty. No
	// omitempty: an empty report must be visible on the wire as an empty value
	// rather than indistinguishable from an older plugin that does not send the
	// field — both cases refuse, but a reader can still tell them apart.
	ProcessName string `json:"process_name"`

	// Echo only after checking the requested entry policy.
	AdhocEntryVersion int `json:"adhoc_entry_version,omitempty"`
}

// The closed `source` vocabulary. A value outside this set means the plugin
// answered a question the host did not ask.
const (
	// WorkflowStartSourceRecordedState: a non-empty recorded_state named a
	// state, and it won.
	WorkflowStartSourceRecordedState = "recorded_state"

	// WorkflowStartSourceStatusMatch: no recorded state applied, and the status
	// named a state.
	WorkflowStartSourceStatusMatch = "status_match"

	// WorkflowStartSourceInitial: neither named a state, so the workflow
	// definition's initial state applies. This is a legitimate answer, not an
	// error.
	WorkflowStartSourceInitial = "initial"
)

// The three historical refusal outcomes must never look alike. Additional
// provider-unavailable and task-not-found read failures have public typed
// codecs in workflow_start_state_error.go. ADR 0015 separates them
// because "the plugin declined", "the plugin cannot answer yet", and "the
// plugin has no such method" call for three different host behaviours:
//
//   - DECLINED (this method, this plugin): the plugin recognizes the ask and
//     refuses it — the task's status is not one it owns, or the workflow cannot
//     be resolved. Distinct from NOT_FOUND, which this protocol also uses for a
//     missing task. A declined mapping fails the enqueue.
//   - NOT_IMPLEMENTED (this method, this plugin build): the plugin ships the
//     handler but its real mapping has not landed. A DISTINGUISHABLE sentinel,
//     deliberately NOT encodable as "no meaningful start state" — the
//     fail-closed task refuses on that latter answer, and two look-alike states
//     here would become a wrong refusal three tasks downstream.
//   - METHOD_NOT_FOUND (no such method): the plugin predates this method. This
//     is NOT unavailability and gets NO fallback: the host must not copy
//     task.Status or fall back to its old hint. Fails closed; the bundled plugin
//     and host ship together, so an installed plugin failing closed IS the
//     upgrade signal.
const (
	// CodeWorkflowStartDeclined is the protocol code for a plugin that
	// recognizes the method and refuses to map this task.
	CodeWorkflowStartDeclined = "WORKFLOW_START_DECLINED"

	// CodeWorkflowStartNotImplemented is the protocol code for a plugin build
	// that carries the handler but not yet the real mapping.
	CodeWorkflowStartNotImplemented = "WORKFLOW_START_NOT_IMPLEMENTED"

	// CodeWorkflowStartUnavailable is the code for a provider temporarily unable
	// to answer the mapping read. Only its matching kind permits host retries.
	CodeWorkflowStartUnavailable = "WORKFLOW_START_UNAVAILABLE"

	// CodeWorkflowStartTaskNotFound retains the existing missing-resource code;
	// its matching kind identifies a missing task rather than an absent method.
	CodeWorkflowStartTaskNotFound = "NOT_FOUND"
)

// The error_kind values carried in ProtocolError.Details. These are the
// classifier vocabulary: a consumer must match the KIND, not the bare code,
// because this protocol uses NOT_FOUND for a missing task as well.
const (
	ErrorKindWorkflowStartDeclined       = "workflow_start_declined"
	ErrorKindWorkflowStartNotImplemented = "workflow_start_not_implemented"
	ErrorKindWorkflowStartUnavailable    = "workflow_start_unavailable"
	ErrorKindWorkflowStartTaskNotFound   = "workflow_start_task_not_found"

	// ErrorKindMethodNotFound is emitted by the plugin dispatcher when no
	// handler is registered for (component, method). Exported so the classifier
	// and the dispatcher that emits it cannot drift apart.
	ErrorKindMethodNotFound = "method_not_found"
)

// ErrorKindDetailKey is the Details map key carrying error_kind. The plugin
// dispatcher, the daemon bridges and the host classifier all read/write this
// one key, so it is named here rather than spelled out at each site.
const ErrorKindDetailKey = "error_kind"

// ErrorWithKind constructs a protocol error carrying Details["error_kind"].
// The daemon bridge emits error_kind so a host can classify a failure without
// string-matching the message; code alone is ambiguous because one code
// (NOT_FOUND) covers several conditions.
func ErrorWithKind(code, message, kind string) *transport.ProtocolError {
	pe := Error(code, message)
	pe.Details = map[string]any{ErrorKindDetailKey: kind}
	return pe
}

// The distinct reasons a workflow_start_state decline can carry, in
// Details[DeclineReasonDetailKey]. A decline is one code
// (CodeWorkflowStartDeclined) covering several conditions; the reason is what
// keeps them distinguishable (AC2(c)).
const (
	// DeclineReasonStatusUnowned: the task's status is not one this plugin owns
	// (model.IsTaskStatus is false) AND the resolved definition declares no
	// state of that name, so the plugin cannot say what the status means. This
	// removes ADR 0014's accepted cost — a silent enqueue fallback on a typo'd
	// status.
	DeclineReasonStatusUnowned = "status_unowned"

	// DeclineReasonNoReachableEntry: the status (or recorded state, or the
	// definition's own initial state) NAMED a state, but that state is terminal
	// or is not reachable from the definition's initial state, so starting the
	// workflow there would not enter it. The name did match — the ruling's point
	// is that naming a TERMINAL state IS the definition of "no meaningful start
	// state" — so this DECLINES instead of mapping-and-flagging. Distinct from
	// status_unowned: there the plugin did not recognize the name at all.
	// (Operator ruling, KB 181e1416-5998-45b1-93df-d4f1df9110e0; ADR 0015.)
	DeclineReasonNoReachableEntry = "no_reachable_entry"

	// DeclineReasonWorkflowUnresolved: the task's process definition could not
	// be resolved at all, so there is nothing to map a status against.
	DeclineReasonWorkflowUnresolved = "workflow_unresolved"
)

// DeclineReasonDetailKey is the Details map key carrying a decline's reason.
// Kept beside ErrorKindDetailKey so the two classification keys are declared in
// one place.
const DeclineReasonDetailKey = "reason"

// ErrorWithKindAndReason constructs a protocol error carrying BOTH
// Details["error_kind"] and Details["reason"]. It exists so a decline can be
// distinguished from another condition sharing its code (error_kind) and from
// another decline of the same kind (reason) without parsing the message.
func ErrorWithKindAndReason(code, message, kind, reason string) *transport.ProtocolError {
	pe := Error(code, message)
	pe.Details = map[string]any{
		ErrorKindDetailKey:     kind,
		DeclineReasonDetailKey: reason,
	}
	return pe
}
