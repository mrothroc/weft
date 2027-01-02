package dispatch

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// AdhocDiagnostic is a host presentation, separate from provider and terminal receipts.
type AdhocDiagnostic struct {
	Code       string         `json:"code,omitempty"`
	Message    string         `json:"message,omitempty"`
	ReasonCode string         `json:"reason_code,omitempty"`
	ErrorKind  string         `json:"error_kind"`
	Details    map[string]any `json:"details,omitempty"`
	Cause      string         `json:"cause"`
	NextStep   string         `json:"next_step"`
}

type RefusalGuidance struct {
	Kind, Cause, NextStep string
}

const implementationDependenciesBlocked = "implementation_dependencies_blocked"

var guidance = map[string]RefusalGuidance{
	"FIX_INPUT_INVALID":                             {Cause: "Invalid fix request.", NextStep: "Supply one stored ad hoc task, --fix-base and --fix-feedback-file together."},
	"FIX_FEEDBACK_INVALID":                          {Cause: "Review text is unavailable or invalid.", NextStep: "Supply a nonblank UTF-8 regular file up to 64 KiB."},
	"FIX_RESUME_UNSUPPORTED":                        {Cause: "A fix starts a fresh session.", NextStep: "Remove session and continuation options."},
	"FIX_PROVIDER_UNSUPPORTED":                      {Cause: "The active provider cannot perform an audited fix.", NextStep: "The active provider lacks fix-round support. Start a fresh dispatch without fix flags, or apply the reviewer feedback in a manual lane."},
	"FIX_POSITION_CHANGED":                          {Cause: "The provider position or stage input changed.", NextStep: "Inspect the task and current approval before retrying."},
	"FIX_BASE_NOT_TASK_RESULT":                      {Cause: "No matching completed delivery for this task.", NextStep: "Check the task and retained local result ref."},
	"FIX_BASE_UNVERIFIABLE":                         {Cause: "The completion or local history cannot be verified.", NextStep: "Inspect the original run and source checkout."},
	"FIX_BASE_MISSING":                              {Cause: "The retained branch is missing.", NextStep: "Inspect the original local delivery."},
	"FIX_BASE_CHANGED":                              {Cause: "The retained branch or source changed.", NextStep: "Verify both tips before retrying."},
	"FIX_BASE_MERGED":                               {Cause: "The source already contains the result.", NextStep: "Use ordinary work on the integrated source."},
	"CLAIM_HANDOFF_INVALID":                         {Cause: "Invalid claim handoff.", NextStep: handoffUsage},
	"CLAIM_HANDOFF_UNSUPPORTED":                     {Cause: "The daemon cannot acknowledge a claim handoff.", NextStep: "Upgrade the active provider to support daemon:adhoc-claim-v1 and restart."},
	"claim_authorship_mismatch":                     {Cause: "The claimant differs from the approved design author.", NextStep: "Use the original author or retry an authorised handoff with a fresh admission key. " + handoffUsage},
	"claim_already_held":                            {Cause: "This actor already holds the claim.", NextStep: "Omit the handoff flags when continuing the same claim."},
	executor.EnvironmentProblemCode:                 {Cause: "The engine reported an environment problem that prevented progress.", NextStep: "Inspect the run for the kind and redacted detail. Repair the environment before retrying or leave the task blocked."},
	daemonproto.ErrorKindAdmissionPolicyRefused:     {Cause: "Provider admission policy refused the pool submission.", NextStep: "Follow the guidance for the reported reason code."},
	daemonproto.AdmissionReasonTaskMissing:          {Cause: "The task does not exist in the selected provider.", NextStep: "Verify the task ID and selected provider before dispatching again."},
	daemonproto.AdmissionReasonTaskStateUnavailable: {Cause: "The task state is unavailable or ineligible for a fresh pool run.", NextStep: "Check the task's current state in its provider before dispatching again."},
	daemonproto.AdmissionReasonTaskHoldConflict:     {Cause: "The task is already claimed.", NextStep: "Pool runs claim at entry. Dispatch an unclaimed task and do not pre-claim it."},

	"adhoc_issuer_authority_absent":             {Cause: "The selected authority root has no enrolled issuer authority for this source.", NextStep: "Set `WEFT_ADHOC_AUTHORITY_ROOT` to an independent private persistent authority directory outside the source and runtime, then enroll or re-export."},
	"adhoc_issuer_authority_unsafe":             {Cause: "The selected authority path is not a private owner-only directory or a regular file.", NextStep: "Repair ownership and permissions (directories 0700, files 0600), or point `WEFT_ADHOC_AUTHORITY_ROOT` at a private authority root."},
	"adhoc_reference_bootstrap_required":        {Cause: "The host issuer or provider attachment is missing or unusable.", NextStep: "Use private authority storage; enroll or repair the attachment."},
	"adhoc_reference_journal_rollback":          {Cause: "The selected issuer cannot prove continuity with the source journal.", NextStep: "For a proven locator mismatch, set `WEFT_ADHOC_AUTHORITY_ROOT` to the validated recorded root. Otherwise run `weft workspace recovery-list --root <root>` in the original runtime."},
	"adhoc_reference_recovery_required":         {Cause: "The issuer has unsettled work that prevents the requested operation.", NextStep: "List retained bindings and settle the named acquisition."},
	"adhoc_reference_legacy_recovery_required":  {Cause: "Legacy effects still need the original host and provider.", NextStep: "Drain with the previous host and provider before upgrade."},
	"adhoc_reference_scope_mismatch":            {Cause: "The reference and selected source, store or task scope disagree.", NextStep: "Verify the selected source and provider store; have the owner check the task scope."},
	"adhoc_reference_provider_unavailable":      {Cause: "The selected provider could not complete this step.", NextStep: "At scope lookup, have the owner check that this task has a published ad hoc scope. After issuance, inspect recovery before retrying."},
	"adhoc_reference_required":                  {Cause: "The endpoint expects a supported signed ad hoc contract.", NextStep: "Check host/provider compatibility."},
	"adhoc_reference_invalid":                   {Cause: "The reference or command failed protocol validation.", NextStep: "Give the provider owner the operation and kind."},
	"adhoc_reference_issuer_untrusted":          {Cause: "The provider could not authenticate the issuer or attachment.", NextStep: "Verify the original issuer and its configured provider trust."},
	"adhoc_reference_cross_lease":               {Cause: "The reference belongs to a different acquisition.", NextStep: "Inspect the original run and recover its binding if retained."},
	"adhoc_reference_expired":                   {Cause: "The reference's valid admission window has ended or clock skew exceeds it.", NextStep: "Check host/provider clocks and settle outstanding work before fresh dispatch."},
	"adhoc_reference_stale":                     {Cause: "The reference is no longer eligible for first use.", NextStep: "Inspect the original acquisition and settle it before redispatch."},
	"adhoc_reference_reused":                    {Cause: "A reference or operation ID was presented with different facts.", NextStep: "Have the provider inspect the exact original operation."},
	"adhoc_reference_cancelled":                 {Cause: "The provider recorded cancellation of that reference.", NextStep: "List recovery records and follow the exact acquisition's settlement state."},
	"adhoc_reference_receipt_missing":           {Cause: "The provider cannot find the original receipt.", NextStep: "Use audited recovery to inspect or obtain a cancellation tombstone."},
	"PROGRESS_REPORT_REFUSED":                   {Cause: "The provider acknowledged and rejected the write.", NextStep: "Correct the reported precondition before redispatch."},
	"PROGRESS_REPORT_UNAVAILABLE":               {Cause: "The host could not confirm the write.", NextStep: "Inspect the run and recovery state before redispatch."},
	"adhoc_dispatch_invalid_input":              {Cause: "The command arguments failed validation.", NextStep: "Correct the reported flag or argument with `weft tasks dispatch --help`."},
	ErrorKindAdhocDispatchTimeoutBelowGateLimit: {Cause: "The explicit ad hoc run timeout is shorter than a gate the run will evaluate requires.", NextStep: "The named minimum covers one gate request. Allow additional time in --timeout for all preceding work, including revisions, or omit --timeout to use the derived default."},
	"PROMPT_SOURCE_CONFLICT":                    {Cause: "More than one prompt source was supplied.", NextStep: "Supply exactly one of --prompt, --prompt-file PATH, or --prompt-file - and retry."},
	"PROMPT_FILE_UNREADABLE":                    {Cause: "The prompt file could not be read.", NextStep: "Correct the path or permissions, then retry."},
	"PROMPT_EMPTY":                              {Cause: "The supplied prompt was empty.", NextStep: "Supply non-empty prompt text, then retry."},
	"PROMPT_TOO_LARGE":                          {Cause: "The supplied prompt exceeded the supported size.", NextStep: "Shorten the prompt or split the work, then retry."},
	"TIMEOUT_INVALID":                           {Cause: "The per-run --timeout was not a positive duration.", NextStep: "Pass a positive Go duration such as 45m, then retry."},
	"DISPATCH_FLAG_UNSUPPORTED":                 {Cause: "The flag is not supported by the selected placement.", NextStep: "Use --placement adhoc or remove the flag."},
	adhoclease.ErrorKindEffectRootMismatch:      {Cause: "The store's effect root differs from its pinned locator.", NextStep: "Run with `WEFT_RUNTIME_DIR` set to the pinned root."},
	"adhoc_dispatch_prepare_failed":             {Cause: "The host could not finish the reported preparation step.", NextStep: "Correct the reported source, task or executor problem before dispatch."},
	implementationDependenciesBlocked:           {Cause: "The provider refused the ad hoc reservation because the task has unfinished direct dependencies.", NextStep: "Complete the blocking tasks, or remove an obsolete dependency with `weft tasks remove_dep --task-id <task-id> --depends-on-task-id <blocker-task-id>`, then dispatch again."},
	daemonproto.RefusalKindClaimedByOther:       {Cause: "The task is already claimed by another actor, so ad hoc preparation could not reserve it.", NextStep: "Run `weft tasks get --task-id <task-id>` to check the current claim. Release a stale claim with `weft tasks release --task-id <task-id> --agent-id <claimant>` (or have that claimant release it), then dispatch again."},
	daemonproto.RefusalKindStatusNotClaimable:   {Cause: "The task status is not claimable, so ad hoc preparation could not reserve it.", NextStep: "Run `weft tasks get --task-id <task-id>` to check the current status, then move the task to a claimable status with `weft tasks update --task-id <task-id> --status <claimable-status> --agent-id <agent-id>` before dispatching again."},
	"adhoc_task_binding_retained":               {Cause: "The task still has an unresolved ad hoc binding left by an earlier run.", NextStep: "Run the reported recover-binding command and follow its instructions for checking the claim."},
	"adhoc_dispatch_provider_refused":           {Cause: "The provider rejected or could not confirm the reported operation.", NextStep: "Give the provider owner the error kind, public message and operation."},
	"dispatch_workflow_required":                {Cause: "The stored task has no resolved workflow.", NextStep: workflowRequiredRemedy},
	projectWorkflowInvalidReason:                {Cause: "The project's active workflow file exists but cannot be loaded.", NextStep: "Fix the file at the reported path and line, then dispatch again."},
	"RANGE_AMBIGUOUS":                           {Cause: "More than one forward path connects the requested states.", NextStep: "Select endpoints with a unique forward path. In the stock workflow, needs_design..claimed is ambiguous because both the direct needs_design -> claimed edge and needs_design -> design_ready -> ready_for_implementation -> claimed connect them. Pass needs_design..ready_for_implementation for the ordinary design approval path (then claim from ready_for_implementation), or needs_design..implement_design for the author route through design_ready, design_resume and design_claimed."},
	"RANGE_ENDPOINT_UNKNOWN":                    {Cause: "An endpoint is not a state in the active workflow.", NextStep: "Choose a state from the reported valid states."},
	"RANGE_INVERTED":                            {Cause: "The requested end precedes the entry in the workflow.", NextStep: "Choose an end reachable after the entry."},
	"RANGE_NOT_CONTIGUOUS":                      {Cause: "The endpoints do not delimit one contiguous forward path.", NextStep: "Choose endpoints on a single forward path."},
	"RANGE_PLACEMENT_UNSUPPORTED":               {Cause: "Bounded foreground execution requires ad hoc placement.", NextStep: "Use --placement adhoc with --stage-range."},
	"RANGE_POSITION_UNAVAILABLE":                {Cause: "The provider could not establish the task's range position.", NextStep: "Ask the provider owner to check the task's current position before retrying."},
	"RANGE_REVISION_OUTSIDE":                    {Cause: "A revision would leave the admitted range.", NextStep: "Inspect the run and choose a range that includes the revision target."},
	"RANGE_SAME_ENDPOINT":                       {Cause: "The entry and end name the same state.", NextStep: "Choose distinct endpoints in forward order."},
	"RANGE_START_MISMATCH":                      {Cause: "The requested entry differs from the task's recorded position.", NextStep: "Use the recorded position as the entry or correct the task's position through its provider."},
	"RANGE_SYNTAX_INVALID":                      {Cause: "The range syntax is invalid.", NextStep: "Supply --stage-range ENTRY..END once with two exact state names."},
	"RANGE_TASK_REQUIRED":                       {Cause: "A workflow range requires a stored task.", NextStep: "Pass the task ID with --stage-range."},
	"RANGE_WORKFLOW_REQUIRED":                   {Cause: "A workflow range requires a resolved staged workflow.", NextStep: "Select a staged workflow for the task."},
	"EXECUTION_FEATURE_UNSUPPORTED":             {Cause: "The selected placement or provider does not support a requested execution feature.", NextStep: "Use a placement and provider that supports the reported feature."},
	"EXECUTION_CONTRACT_UNSUPPORTED":            {Cause: "The execution contract or its version is unsupported.", NextStep: "Check the host and provider execution contract versions."},
	"adhoc_dispatch_run_failed":                 {Cause: "The foreground run did not complete successfully.", NextStep: "Inspect the reported run error and any recovery evidence before redispatch."},
	executor.GateRunBudgetReason:                {Cause: "The run budget ran out for starting the gate.", NextStep: "Increase --timeout to cover work before each gate and its full request limit."},
	executor.RunTimeoutReason:                   {Cause: "The ad hoc run exhausted its wall-clock budget across stages, attempts and gates.", NextStep: "Inspect retained work with weft workspace recovery-list before redispatching with a longer --timeout."},
	executor.ExecutionTimeoutReason:             {Cause: "An engine attempt ran past its effective execution_timeout. A clean, undelivered, unmoved branch can be removed after proven drain.", NextStep: "Inspect any retained result or recovery material, or the reported error after removal. Adjust the stage's execution_timeout (workflow stage execution, or the executor's execution_timeout in daemon.yaml) before redispatch."},
	executor.EngineUnauthenticated:              {Cause: "The engine could not authenticate with its model provider: no credential is configured, or the provider rejected it.", NextStep: "Log in to the engine's model provider, or supply its API key, in the environment you dispatch from; then redispatch. The engine_failure line quotes the engine's own message."},
	iexecutor.EngineAuthUnavailable:             {Cause: "The selected engine's readiness probe proved no usable model-provider credential, before any run effect.", NextStep: "Log in to the engine's model provider, or supply its API key, in the environment you dispatch from; then redispatch."},
	"EXECUTOR_REQUIRED":                         {Cause: "The run needs a selected executor.", NextStep: "Supply --executor with one of the available executors."},
	"STAGE_ENGINE_UNAVAILABLE":                  {Cause: "The selected executor cannot run here.", NextStep: "Repair the named executor or select an available one."},
	"STAGE_MODEL_REQUIRED":                      {Cause: "The selected stage needs a model to open its session.", NextStep: "Supply --model or configure the model for this executor or stage."},
}

// admissionPolicyDiagnostic retains only the reason from a validated reply.
type admissionPolicyDiagnostic struct{ reason string }

func (e *admissionPolicyDiagnostic) Error() string {
	return daemonproto.ErrorKindAdmissionPolicyRefused + " (" + e.reason + "): " + guidance[e.reason].Cause
}

// DiagnoseAdmissionPolicy renders definite pre-admission refusals from the
// host's audit check and the provider's admission and guarded-dispatch policies.
func DiagnoseAdmissionPolicy(err error) *AdhocDiagnostic {
	var audit *GateAuditCapabilityRequiredError
	if errors.As(err, &audit) {
		return &AdhocDiagnostic{
			ErrorKind: audit.ReasonCode(), ReasonCode: audit.ReasonCode(), Message: audit.Error(),
			Cause:    "The bound daemon cannot store gate evaluation effort.",
			NextStep: "Upgrade the daemon provider and restart, or remove the effective effort setting for the named stage.",
		}
	}
	var policy *admissionPolicyDiagnostic
	if !errors.As(err, &policy) {
		return DiagnoseGuardedRefusal(err)
	}
	row := guidance[policy.reason]
	return &AdhocDiagnostic{
		Code: transport.ProtocolCodeConflict, ErrorKind: daemonproto.ErrorKindAdmissionPolicyRefused,
		ReasonCode: policy.reason, Message: row.Cause, Cause: row.Cause, NextStep: row.NextStep,
	}
}

func AdhocRefusalGuidance() []RefusalGuidance {
	rows := make([]RefusalGuidance, 0, len(guidance))
	for _, kind := range slices.Sorted(maps.Keys(guidance)) {
		row := guidance[kind]
		row.Kind = kind
		rows = append(rows, row)
	}
	return rows
}

const invalidAdhocInput = "adhoc_dispatch_invalid_input"

// Typed reason codes for ad hoc CLI input refusals. Each names a precondition,
// never a partial effect; the CLI refuses before any dispatch work starts.
const (
	ReasonPromptSourceConflict = "PROMPT_SOURCE_CONFLICT"
	ReasonPromptFileUnreadable = "PROMPT_FILE_UNREADABLE"
	ReasonPromptEmpty          = "PROMPT_EMPTY"
	ReasonPromptTooLarge       = "PROMPT_TOO_LARGE"
	ReasonTimeoutInvalid       = "TIMEOUT_INVALID"
	ReasonFlagUnsupported      = "DISPATCH_FLAG_UNSUPPORTED"
)

// inputRefusal carries a stable reason code for a CLI-side flag refusal.
type inputRefusal struct {
	reason string
	err    error
}

func (e *inputRefusal) Error() string      { return e.err.Error() }
func (e *inputRefusal) Unwrap() error      { return e.err }
func (e *inputRefusal) ReasonCode() string { return e.reason }

// RefuseInput wraps a CLI-side refusal with its stable reason code.
func RefuseInput(reason string, err error) error { return &inputRefusal{reason: reason, err: err} }

type adhocInputError struct{ error }

func (e *adhocInputError) Unwrap() error { return e.error }

// ReasonCode preserves a wrapped flag refusal's specific code; a plain input
// error keeps the umbrella adhoc_dispatch_invalid_input code.
func (e *adhocInputError) ReasonCode() string {
	var reason interface{ ReasonCode() string }
	if errors.As(e.error, &reason) {
		if code := reason.ReasonCode(); code != "" {
			return code
		}
	}
	return invalidAdhocInput
}
func InvalidAdhocInput(err error) error { return &adhocInputError{err} }

// typedProviderPreconditionRefusal recognizes the bounded refusal token a
// provider returns on a refused reserve receipt. The receipt carries no typed
// field for policy preconditions, so the stable check name is the token prefix.
func typedProviderPreconditionRefusal(err error) (check, token string) {
	if err == nil {
		return "", ""
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, inner := range joined.Unwrap() {
			if check, token := typedProviderPreconditionRefusal(inner); check != "" {
				return check, token
			}
		}
		return "", ""
	}
	if message := strings.TrimSpace(err.Error()); message == implementationDependenciesBlocked || strings.HasPrefix(message, implementationDependenciesBlocked+"_") {
		return implementationDependenciesBlocked, message
	}
	if inner := errors.Unwrap(err); inner != nil {
		return typedProviderPreconditionRefusal(inner)
	}
	return "", ""
}

func DiagnoseAdhoc(out DispatchOutcome, err error) *AdhocDiagnostic {
	if err == nil {
		return nil
	}
	if policy := DiagnoseAdmissionPolicy(err); policy != nil {
		return policy
	}
	var entry *daemonproto.WorkflowEntryDeclinedError
	if errors.As(err, &entry) && entry != nil {
		details := map[string]any{"entry_state": entry.EntryState, "working_entry_state": entry.WorkingEntryState}
		if entry.ApprovedRevision != "" {
			details["approved_revision"] = entry.ApprovedRevision
		}
		return &AdhocDiagnostic{
			Code: daemonproto.CodeWorkflowStartDeclined, ErrorKind: daemonproto.ErrorKindWorkflowStartDeclined,
			ReasonCode: daemonproto.DeclineReasonEntryNotAdmitted, Message: entry.Error(), Details: details,
			Cause:    "The provider cannot admit this workflow entry after reservation.",
			NextStep: fmt.Sprintf("Use entry state %q.", entry.WorkingEntryState),
		}
	}
	var progress *executor.ProgressReportError
	workflow, workflowRefused := AsWorkflowSelectionRefusal(err)
	var workflowRange *worker.RangeError
	var reason interface{ ReasonCode() string }
	preconditionCheck, preconditionToken := typedProviderPreconditionRefusal(err)
	var published interface {
		PublicAdhocError() *transport.ProtocolError
	}
	var protocol *transport.ProtocolError
	d := &AdhocDiagnostic{ErrorKind: "adhoc_dispatch_prepare_failed"}
	switch {
	case errors.As(err, &progress):
		d.ErrorKind = "PROGRESS_REPORT_" + strings.ToUpper(progress.Outcome)
	case workflowRefused:
		d.ErrorKind = workflow.Reason()
	case errors.As(err, &workflowRange):
		d.ErrorKind = workflowRange.Reason
	case errors.As(err, &reason):
		d.ErrorKind = reason.ReasonCode()
	}
	if errors.As(err, &published) {
		protocol = published.PublicAdhocError()
	}
	if protocol == nil {
		errors.As(err, &protocol)
	}
	if protocol != nil {
		d.Code, d.Message, d.Details = protocol.Code, protocol.Message, protocol.Details
		if kind := protocol.ErrorKind(); kind != "" {
			if d.ErrorKind != "adhoc_dispatch_prepare_failed" && d.ErrorKind != kind {
				d.ReasonCode = d.ErrorKind
			}
			d.ErrorKind = kind
		} else if d.ErrorKind == "adhoc_dispatch_prepare_failed" {
			if reason, ok := protocol.Details["reason"].(string); ok && guidance[reason].Cause != "" {
				d.ErrorKind = reason
			} else {
				d.ErrorKind = "adhoc_dispatch_provider_refused"
			}
		}
	} else if preconditionCheck != "" {
		d.ErrorKind = preconditionCheck
	} else if out.Observation != nil && d.ErrorKind == "adhoc_dispatch_prepare_failed" {
		d.ErrorKind = "adhoc_dispatch_run_failed"
		// A typed run reason with its own guidance row names a specific remedy.
		var handled *executor.HandledRunError
		var timeout *executor.ExecutionTimeoutError
		if errors.As(err, &handled) && handled.Reason != executor.GateRunBudgetReason && guidance[handled.Reason].Cause != "" {
			d.ReasonCode = handled.Reason
		} else if errors.As(err, &timeout) {
			d.ReasonCode = executor.ExecutionTimeoutReason
		}
	}
	guidanceKind := d.ErrorKind
	if d.ReasonCode != "" {
		guidanceKind = d.ReasonCode
	}
	row, ok := guidance[guidanceKind]
	switch {
	case ok:
	case workflowRange != nil:
		row = guidance["RANGE_SYNTAX_INVALID"]
	case protocol != nil:
		row = guidance["adhoc_dispatch_provider_refused"]
	default:
		row = guidance["adhoc_dispatch_prepare_failed"]
	}
	d.Cause, d.NextStep = row.Cause, row.NextStep
	var missing *missingDispatchInputs
	if errors.As(err, &missing) {
		d.NextStep = missing.remedy
	}
	// A retained task binding names its exact recovery command in the refusal
	// itself, so the operator does not have to re-run recovery-list to find it.
	var retainedBinding *adhoclease.TaskBindingRetainedError
	if errors.As(err, &retainedBinding) {
		d.NextStep = retainedBindingNextStep(retainedBinding)
	}
	// A runtime-root change names both physical effect roots and the pinned
	// runtime root instead of leaving the operator to infer either path.
	var effectRoot *adhoclease.EffectRootMismatchError
	if errors.As(err, &effectRoot) {
		d.Cause = fmt.Sprintf("The store is pinned to effect root %s but was opened with %s.", effectRoot.Pinned, effectRoot.Current)
		d.NextStep = fmt.Sprintf("Run with WEFT_RUNTIME_DIR set to %s and redispatch.", shellWord(effectRoot.PinnedRuntimeRoot()))
	}
	if protocol == nil {
		if preconditionCheck != "" {
			d.Message = preconditionToken
		} else {
			d.Message = err.Error()
		}
	}
	if budget, ok := gateBudgetFailure(out, err); ok {
		d.setGateBudget(out, budget)
	}
	if d.ReasonCode == executor.ExecutionTimeoutReason {
		d.NextStep = executionTimeoutNextStep(out.Result, err)
		if branch := out.LeaseBranchDisposition; branch != nil && branch.State == executor.LeaseBranchRemoved {
			d.NextStep = "The clean lease branch was removed. Inspect the run error, then adjust the effective execution_timeout before redispatch."
		}
		if out.SnapshotDeadline && (out.Result == nil || out.Result.ResultKind != executor.UncommittedSnapshotReason) {
			d.NextStep = "The snapshot exceeded its own deadline. Recover the engine files from the retained workspace before redispatch. " + d.NextStep
		}
		if out.SnapshotStatus == executor.SnapshotPublicationUnconfirmed {
			d.NextStep = "The snapshot ref update could not be confirmed. Inspect the retained workspace and branch before cleanup. " + d.NextStep
		}
	}
	var rootAdvice interface{ RecordedAuthorityRootAdvice() string }
	if d.ErrorKind == "adhoc_reference_journal_rollback" && errors.As(err, &rootAdvice) {
		d.Cause = "The selected authority root differs from the validated root recorded for this source."
		d.NextStep = fmt.Sprintf("Set WEFT_ADHOC_AUTHORITY_ROOT to %s and redispatch.", shellWord(rootAdvice.RecordedAuthorityRootAdvice()))
	} else if d.ErrorKind == "adhoc_reference_provider_unavailable" {
		var stage interface{ AdhocScopeLookup() }
		if errors.As(err, &stage) {
			d.NextStep = "Ask the provider owner to check that this task has a published ad hoc scope."
		} else {
			d.NextStep = "Inspect the original operation and its recovery state before redispatch."
		}
	}
	if report := stateRefusal(out, err); report != nil {
		// Keep delivery and cleanup errors visible if settlement also failed.
		if out.Observation != nil && out.Observation.Terminal.Confirmed && out.Observation.Terminal.Kind == executor.TerminalReportFail && settledDispatchError(err) {
			if protocol == nil && report.Err != nil {
				d.Message = report.Err.Error()
			}
			if strings.TrimSpace(d.Message) == "" || d.Message == "report_refused" {
				d.Message = "The provider refused workflow entry without a specific reason."
			}
		}
		d.NextStep = "Run weft workspace recovery-list --root <checkout> in the original checkout. " +
			"Follow “After an interrupted or failed ad hoc run” in weft docs get --topic multi-executor. " +
			"Settle any retained binding, check the task and claim with weft tasks get, and follow provider rules to release any stale claim. Resolve the blocker before redispatch or cancel through the provider."
	}
	if out.Recovery != nil && out.Recovery.NextStep != "" {
		d.NextStep += " " + out.Recovery.NextStep
	}
	return d
}

// retainedBindingNextStep quotes the recovery-list argv so the operator can
// paste the exact audited recover-binding command without re-listing bindings.
func retainedBindingNextStep(binding *adhoclease.TaskBindingRetainedError) string {
	if len(binding.Command) == 0 {
		return "Run weft workspace recovery-list for this root, then run the reported recover-binding command before dispatching this task again."
	}
	quoted := make([]string, len(binding.Command))
	for i, arg := range binding.Command {
		quoted[i] = shellWord(arg)
	}
	return "Run " + strings.Join(quoted, " ") + " before dispatching this task again."
}

func shellWord(s string) string {
	if s != "" && !strings.ContainsFunc(s, isShellUnsafe) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// isShellUnsafe reports whether r needs quoting in a shell word.
func isShellUnsafe(r rune) bool {
	safe := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-./:", r)
	return !safe
}

// executionTimeoutNextStep names what a timed-out run retained. Work the engine
// committed before the limit survives on the result branch, so the operator
// recovers it from that ref and head, then fits the stage's limit.
func executionTimeoutNextStep(result *ResultReference, err error) string {
	limit := "its execution_timeout"
	var timeout *executor.ExecutionTimeoutError
	if errors.As(err, &timeout) && timeout.Timeout > 0 {
		limit = "execution_timeout " + timeout.Timeout.String()
	}
	raise := "raise the stage's execution_timeout (workflow stage execution, or the executor's execution_timeout in daemon.yaml) and redispatch"
	if result == nil || result.RefName == "" || result.HeadCommit == "" {
		return "The run stopped at " + limit + "; inspect the reported run error and any retained workspace, then " + raise + "."
	}
	if result.ResultKind == executor.UncommittedSnapshotReason {
		return fmt.Sprintf("The run stopped at %s. Inspect the uncommitted engine snapshot on %s at %s (base %s), recover the changes, then %s.", limit, result.RefName, result.HeadCommit, result.BaseCommit, raise)
	}
	if result.HeadCommit == result.BaseCommit {
		return fmt.Sprintf("The run stopped at %s with no commit on its retained branch %s (head is still base %s); %s.", limit, result.RefName, result.HeadCommit, raise)
	}
	return fmt.Sprintf("The engine's committed work is retained on %s at %s (base %s); the run stopped at %s before completing. Inspect that commit and integrate or continue it from the branch, or %s.", result.RefName, result.HeadCommit, result.BaseCommit, limit, raise)
}
