package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/transition"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/designtransition"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	taskservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

type handlerTaskLifecycleUpdate struct {
	status            *model.TaskStatus
	claimedBy         *string
	claimedAt         **time.Time
	completedAt       **time.Time
	assignedTo        *string
	expectedUpdatedAt *time.Time
}

func (u handlerTaskLifecycleUpdate) Status() *model.TaskStatus { return u.status }
func (u handlerTaskLifecycleUpdate) ClaimedBy() *string        { return u.claimedBy }
func (u handlerTaskLifecycleUpdate) ClaimedAt() **time.Time    { return u.claimedAt }
func (u handlerTaskLifecycleUpdate) CompletedAt() **time.Time  { return u.completedAt }
func (u handlerTaskLifecycleUpdate) AssignedTo() *string       { return u.assignedTo }

// ExpectedUpdatedAt returns the OCC token the caller observed when reading
// the task. When non-nil, the storage layer compares it against the row's
// updated_at and rejects with model.ErrConflict if the row has changed since.
// An earlier change fixed a regression where this returned nil unconditionally,
// silently dropping the OCC contract for callers using the
// StorageAdapter→update_lifecycle IPC bridge.
func (u handlerTaskLifecycleUpdate) ExpectedUpdatedAt() *time.Time { return u.expectedUpdatedAt }

// --- request types for release, task, design handlers ---

// releaseGetRequest is the request envelope for get/delete release.
type releaseGetRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

// releaseCreateRequest is the request envelope for create_release.
type releaseCreateRequest struct {
	Entity string              `json:"entity"`
	Body   model.CreateRelease `json:"body"`
}

// releaseUpdateRequest is the request envelope for update_release.
//
// AllowSkipCodeReview, Force, Operator, and BypassReason are
// operator-side knobs for the release_shipped guardrail bypass:
//
//   - Bare Force=true on an in_progress→deployed transition is rejected.
//     The operator must set AllowSkipCodeReview=true explicitly so the
//     bypass is intentional rather than reflex (Force=true exists as a
//     general escape hatch and shouldn't accidentally skip code review).
//   - When AllowSkipCodeReview is set, the gate passes the
//     CodeReviewEvidence subcheck but surfaces an advisory
//     `code_review_bypass` violation that names the operator + reason in
//     the gate output, and the handler writes a structured slog.Warn
//     audit entry (release_id + operator + timestamp + reason).
type releaseUpdateRequest struct {
	Entity              string              `json:"entity"`
	ID                  string              `json:"id"`
	Body                model.UpdateRelease `json:"body"`
	Force               bool                `json:"force,omitempty"`
	AllowSkipCodeReview bool                `json:"allow_skip_code_review,omitempty"`
	Operator            string              `json:"operator,omitempty"`
	BypassReason        string              `json:"bypass_reason,omitempty"`
	CodeReviewDeferrals json.RawMessage     `json:"code_review_deferrals,omitempty"`
}

// taskGetRequest is the request envelope for get/delete task.
type taskGetRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

// taskCreateRequest is the request envelope for create_task.
type taskCreateRequest struct {
	Entity string           `json:"entity"`
	Body   model.CreateTask `json:"body"`
}

// taskUpdateRequest is the request envelope for update_task.
type taskUpdateRequest struct {
	Entity string         `json:"entity"`
	ID     string         `json:"id"`
	Body   taskUpdateBody `json:"body"`
}

type taskUpdateBody struct {
	model.UpdateTaskData
	Status      *model.TaskStatus `json:"status,omitempty"`
	ClaimedBy   *string           `json:"claimed_by,omitempty"`
	ClaimedAt   **time.Time       `json:"claimed_at,omitempty"`
	CompletedAt **time.Time       `json:"completed_at,omitempty"`
	// ExpectedUpdatedAt is the OCC token received over the wire from the
	// StorageAdapter (RFC3339Nano string). It is not part of model.UpdateTaskData
	// because that struct uses `json:"-"` for ExpectedUpdatedAt; the IPC
	// envelope carries the OCC value as an explicit sibling field on the
	// body. Consumed by BOTH update_lifecycle (handlerTaskLifecycleUpdate
	// plumbs it directly into the lifecycle store call) AND update
	// (handleUpdateTask copies it into model.UpdateTaskData.ExpectedUpdatedAt
	// before calling store.UpdateTask, so the SQLite updateTaskRow path sees
	// the OCC token via p.ExpectedUpdatedAt).
	ExpectedUpdatedAt *time.Time `json:"expected_updated_at,omitempty"`
}

func (b *taskUpdateBody) UnmarshalJSON(data []byte) error {
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawFields); err != nil {
		return err
	}
	type taskUpdateBodyData struct {
		model.UpdateTaskData
		Status    *model.TaskStatus `json:"status,omitempty"`
		ClaimedBy *string           `json:"claimed_by,omitempty"`
	}
	var aux taskUpdateBodyData
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	b.UpdateTaskData = aux.UpdateTaskData
	b.Status = aux.Status
	b.ClaimedBy = aux.ClaimedBy

	claimedRaw, hasClaimedAt := rawFields["claimed_at"]
	completedRaw, hasCompletedAt := rawFields["completed_at"]
	claimedAt, err := decodeNullableTaskTime(claimedRaw, hasClaimedAt)
	if err != nil {
		return fmt.Errorf("claimed_at: %w", err)
	}
	completedAt, err := decodeNullableTaskTime(completedRaw, hasCompletedAt)
	if err != nil {
		return fmt.Errorf("completed_at: %w", err)
	}
	b.ClaimedAt = claimedAt
	b.CompletedAt = completedAt

	// Parse expected_updated_at as the OCC token (RFC3339Nano on the wire,
	// mirroring the claim_task handler). Absent or null means the handler
	// decides whether to provide a compatibility token before calling storage.
	if expectedRaw, present := rawFields["expected_updated_at"]; present && string(expectedRaw) != "null" {
		var s string
		if err := json.Unmarshal(expectedRaw, &s); err != nil {
			return fmt.Errorf("expected_updated_at: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return fmt.Errorf("expected_updated_at: %w", err)
		}
		b.ExpectedUpdatedAt = &t
	}
	return nil
}

func decodeNullableTaskTime(raw json.RawMessage, present bool) (**time.Time, error) {
	if !present {
		return nil, nil
	}
	if string(raw) == "null" {
		var nilTime *time.Time
		return &nilTime, nil
	}
	var t time.Time
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	tPtr := &t
	return &tPtr, nil
}

// taskBatchUpdateRequest is the request envelope for batch_update tasks.
type taskBatchUpdateRequest struct {
	Entity string                `json:"entity"`
	Filter model.BatchTaskFilter `json:"filter"`
	Update model.BatchTaskUpdate `json:"update"`
}

// designGetRequest is the request envelope for get/delete design.
// Filter is used by GetDesignByTaskID (task_id filter on the get method).
type designGetRequest struct {
	Entity string          `json:"entity"`
	ID     string          `json:"id"`
	Filter json.RawMessage `json:"filter"`
}

// designFilterTaskID extracts task_id from a filter for GetDesignByTaskID.
type designFilterTaskID struct {
	TaskID string `json:"task_id"`
}

// designCreateRequest is the request envelope for create_design.
type designCreateRequest struct {
	Entity string             `json:"entity"`
	Body   model.CreateDesign `json:"body"`
}

var (
	releaseLifecycleOnce sync.Once
	releaseLifecycleDef  *process.ProcessDefinition
	releaseLifecycleErr  error
)

var releaseTransitionGates = map[string]transition.GateFunc{
	"plan_review":     runPlanReviewGate,
	"release_shipped": runReleaseShippedGate,
}

// registerReleaseHandlers registers real handlers for Release, Task, and
// Design entities backed by the provided storage.Store.
func registerReleaseHandlers(d *storageDispatcher, store storage.Store) {
	// --- Releases ---
	d.register("list", "releases", handleListReleases(store))
	d.register("get", "releases", handleGetRelease(store))
	d.register("create", "releases", handleCreateRelease(store))
	d.register("update", "releases", handleUpdateRelease(store))
	d.register("delete", "releases", handleDeleteRelease(store))

	// --- Tasks ---
	d.register("list", "tasks", handleListTasks(store))
	d.register("get", "tasks", handleGetTask(store))
	d.register("create", "tasks", handleCreateTask(store))
	d.register("update", "tasks", handleUpdateTask(store))
	d.register("update_lifecycle", "tasks", handleUpdateTaskLifecycle(store))
	d.register("delete", "tasks", handleDeleteTask(store))
	d.register("claim", "tasks", handleClaimTask(store))
	d.register("batch_update", "tasks", handleBatchUpdateTasks(store))

	// --- Designs ---
	d.register("list", "designs", handleListDesigns(store))
	d.register("get", "designs", handleGetDesign(store))
	d.register("create", "designs", handleCreateDesign(store))
	d.register("update", "designs", handleUpdateDesign(store))
	d.register("delete", "designs", handleDeleteDesign(store))
}

// --- Release handlers ---

func handleListReleases(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var filter storage.ReleaseFilter
		if err := decodeListFilter(params, &filter); err != nil {
			return nil, err
		}
		resolved, ids, err := resolveStorageScope(ctx, store, params)
		if err != nil {
			return nil, err
		}
		filter.ProjectIDs = ids
		releases, err := store.ListReleases(ctx, filter)
		if err != nil {
			return nil, mapStoreError(err, "release")
		}
		return scopedListEnvelope(releases, resolved, filter)
	}
}

func handleGetRelease(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req releaseGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid get release params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		release, err := store.GetRelease(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "release")
		}
		return json.Marshal(release)
	}
}

func handleCreateRelease(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req releaseCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create release params: %v", err)}
		}
		release, err := store.CreateRelease(ctx, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "release")
		}
		return json.Marshal(release)
	}
}

func handleUpdateRelease(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req releaseUpdateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid update release params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}

		deferrals, err := releasecode.DecodeDeferrals(req.CodeReviewDeferrals)
		if err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
		}
		intent := taskservice.ReleaseTransitionIntent{
			Force: req.Force, AllowSkipCodeReview: req.AllowSkipCodeReview,
			Operator: req.Operator, Reason: req.BypassReason, Deferrals: deferrals,
		}
		if intent.Deferrals != nil {
			release, err := UpdateReleaseWithDeferrals(ctx, store, req.ID, req.Body, intent)
			if err != nil {
				return nil, err
			}
			return json.Marshal(release)
		}
		if req.Body.Status != nil {
			current, err := store.GetRelease(ctx, req.ID)
			if err != nil {
				return nil, mapStoreError(err, "release")
			}
			if *req.Body.Status != current.Status {
				// Only a release with at least one per-reviewer attempt row
				// commits through the atomic writer: it is the single place a
				// version 2 release review decision (and any deferral audit)
				// lands in the same transaction as the status change. A release
				// with no attempt rows takes the unchanged version 1 path below
				// (runReleaseTransition then UpdateRelease). A store that cannot
				// answer the attempts read refuses instead of falling back.
				if current.Status == string(model.ReleaseStatusInProgress) && *req.Body.Status == string(model.ReleaseStatusDeployed) {
					hasAttempts, err := releaseDeployHasAttempts(ctx, store, req.ID)
					if err != nil {
						return nil, err
					}
					if hasAttempts {
						release, err := UpdateReleaseWithDeferrals(ctx, store, req.ID, req.Body, intent)
						if err != nil {
							return nil, err
						}
						return json.Marshal(release)
					}
				}
				if err := runReleaseTransition(ctx, store, req.ID, current.Status, *req.Body.Status, intent); err != nil {
					return nil, err
				}
			}
		}

		release, err := store.UpdateRelease(ctx, req.ID, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "release")
		}
		return json.Marshal(release)
	}
}

// releaseDeployHasAttempts reports whether the release has any per-reviewer
// release review attempt row. The routing uses it to choose the version 2
// atomic writer; a release with none keeps the unchanged version 1 deploy path.
// The read is a required part of the store, so a failing read refuses the
// deploy instead of silently selecting version 1.
func releaseDeployHasAttempts(ctx context.Context, store storage.Store, releaseID string) (bool, error) {
	attempts, err := store.LatestReleaseReviewAttempts(ctx, releaseID)
	if err != nil {
		return false, &ProtocolError{Code: "GATE_FAILED", Message: fmt.Sprintf("could not read per-reviewer release review attempts: %v; resolve the store failure and retry", err)}
	}
	return len(attempts) != 0, nil
}

// RunReleaseTransitionGate evaluates the release-lifecycle transition gates
// for a status change. It is the single shared entrypoint used by both the
// storage-protocol release-update handler and the in-process release service
// so the two enforcement boundaries cannot drift.
func RunReleaseTransitionGate(ctx context.Context, store storage.Store, releaseID, currentStatus, newStatus string, intent taskservice.ReleaseTransitionIntent) error {
	return runReleaseTransition(ctx, store, releaseID, currentStatus, newStatus, intent)
}

// runReleaseTransition evaluates the release-lifecycle transition gates for
// a status change. The operator-side bypass knobs arrive as an explicit
// service.ReleaseTransitionIntent built from the request-body fields —
// separating the bypass shape from model.UpdateRelease keeps the operator
// escape hatch off the release entity (it isn't persisted state).
func runReleaseTransition(ctx context.Context, store storage.Store, releaseID, currentStatus, newStatus string, intent taskservice.ReleaseTransitionIntent) error {
	if intent.Deferrals != nil {
		return &ProtocolError{Code: "GATE_FAILED", Message: "code-review deferrals require the atomic release update"}
	}
	result, output, err := evaluateReleaseTransition(ctx, store, releaseID, currentStatus, newStatus, intent)
	if err != nil {
		return err
	}
	// This path commits no release review decision. If the gate's own read saw
	// attempt rows that the router's read did not, refuse rather than drop it.
	if input, ok := output.Data.(gates.ReleaseDeployInput); ok && input.CodeReview.HasAttempts {
		return &ProtocolError{Code: "GATE_FAILED", Message: fmt.Sprintf("release %s: per-reviewer release review attempts appeared after the deploy path was chosen; retry the deploy", releaseID)}
	}
	logReleaseTransitionAdvisories(ctx, releaseID, currentStatus, newStatus, result)
	return nil
}

func evaluateReleaseTransition(ctx context.Context, store storage.Store, releaseID, currentStatus, newStatus string, intent taskservice.ReleaseTransitionIntent) (coregate.RunResult, coregate.StageOutput, error) {
	def, err := cachedReleaseLifecycleDefinition()
	if err != nil {
		return coregate.RunResult{}, coregate.StageOutput{}, &ProtocolError{Code: "GATE_FAILED", Message: fmt.Sprintf("release transition gate failed to load workflow: %v", err)}
	}
	// Universal release targets are reachable from terminal statuses too.
	if currentStatus != newStatus && !slices.Contains(def.Transitions[currentStatus], newStatus) &&
		!slices.Contains(def.Universal, newStatus) {
		return coregate.RunResult{}, coregate.StageOutput{}, &ProtocolError{
			Code:    "UNDEFINED_TRANSITION",
			Message: fmt.Sprintf("release %s: undefined transition %s -> %s", releaseID, currentStatus, newStatus),
		}
	}

	// Bare `force=true` is rejected on the in_progress→deployed
	// transition. Operators must set allow_skip_code_review explicitly so
	// the bypass is intentional and audit-loggable. force without the
	// explicit skip flag isn't an accidental success path. The predicate
	// is shared with ReleaseService.Update so the two enforcement
	// boundaries cannot drift.
	if intent.BareForceDeployRejected(currentStatus, newStatus) {
		return coregate.RunResult{}, coregate.StageOutput{}, &ProtocolError{
			Code:    "GATE_BLOCKED",
			Message: fmt.Sprintf("release %s: bare force=true is not accepted for in_progress→deployed; use allow_skip_code_review=true with operator + bypass_reason to explicitly bypass the release-scoped code-review gate", releaseID),
		}
	}

	// Record the bypass intent BEFORE running the gate so even a
	// downstream failure still leaves an operator-attributable trail
	// (matches the audit-log shape captured in the original bypass decision).
	if currentStatus == "in_progress" && newStatus == "deployed" && intent.AllowSkipCodeReview {
		operator := intent.Operator
		if operator == "" {
			operator = "(operator unknown)"
		}
		reason := intent.Reason
		if reason == "" {
			reason = "(no reason supplied)"
		}
		slog.WarnContext(ctx, "release_shipped: code-review gate bypassed via --allow-skip-code-review",
			"release_id", releaseID,
			"operator", operator,
			"reason", reason,
			"audit", true,
		)
	}

	evidence, err := buildReleaseTransitionEvidence(ctx, store, releaseID, currentStatus, newStatus, intent)
	if err != nil {
		return coregate.RunResult{}, coregate.StageOutput{}, err
	}

	res, err := transition.Run(ctx, def, currentStatus, newStatus, evidence, releaseTransitionGates)
	if err != nil {
		return coregate.RunResult{}, coregate.StageOutput{}, &ProtocolError{Code: "GATE_FAILED", Message: fmt.Sprintf("release transition gate failed to execute: %v", err)}
	}
	if res.Accepted {
		return res, evidence, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "release %s cannot transition to %s: %d gate violation(s):\n", releaseID, newStatus, len(res.Violations))
	writeReleaseTransitionGateSources(&b, def, currentStatus, newStatus)
	for i, v := range res.Violations {
		if finding, ok := planSeamFinding(res.Annotations, i); ok {
			fmt.Fprintf(&b, "  %d. [%s/%s source=%s] %s %s\n", i+1, v.Severity, v.Type,
				finding.Source, v.Description, finding.RecommendationText())
		} else {
			fmt.Fprintf(&b, "  %d. [%s/%s] %s\n", i+1, v.Severity, v.Type, v.Description)
		}
	}
	return coregate.RunResult{}, coregate.StageOutput{}, &ProtocolError{Code: "GATE_BLOCKED", Message: b.String()}
}

// logReleaseTransitionAdvisories emits a slog.Warn entry for each
// non-blocking gate violation (severity WARNING or info) that rode
// along with a passing gate result. This is the operator-visible
// surface for the stale-snapshot WARNING — without it the finding is
// computed by the gate but invisible to operators on the success path.
// See the call site for the architectural rationale.
func logReleaseTransitionAdvisories(ctx context.Context, releaseID, currentStatus, newStatus string, result coregate.RunResult) {
	for i, violation := range result.Violations {
		switch violation.Severity {
		case "WARNING", "warning", "info", "INFO":
			attrs := []slog.Attr{
				slog.String("release_id", releaseID),
				slog.String("from_status", currentStatus),
				slog.String("to_status", newStatus),
				slog.String("severity", violation.Severity),
				slog.String("type", violation.Type),
				slog.String("description", violation.Description),
			}
			if finding, ok := planSeamFinding(result.Annotations, i); ok {
				attrs = append(attrs, slog.String("rule_id", finding.RuleID), slog.String("source", finding.Source),
					slog.String("recommendation", finding.RecommendationText()))
			}
			slog.LogAttrs(ctx, slog.LevelWarn, "release transition gate advisory", attrs...)
		}
	}
}

func planSeamFinding(annotations []any, index int) (pluginreview.Finding, bool) {
	if index >= len(annotations) {
		return pluginreview.Finding{}, false
	}
	finding, ok := annotations[index].(pluginreview.Finding)
	return finding, ok
}

func writeReleaseTransitionGateSources(b *strings.Builder, def *process.ProcessDefinition, currentStatus, newStatus string) {
	bound := transition.BoundGates(def, currentStatus, newStatus)
	if len(bound) == 0 {
		return
	}
	sources := make([]string, 0, len(bound))
	for _, gateName := range bound {
		sources = append(sources, "local:"+gateName+" (deterministic transition gate)")
	}
	label := "source"
	if len(sources) > 1 {
		label = "sources"
	}
	fmt.Fprintf(b, "%s: %s\n", label, strings.Join(sources, ", "))
}

func cachedReleaseLifecycleDefinition() (*process.ProcessDefinition, error) {
	releaseLifecycleOnce.Do(func() {
		releaseLifecycleDef, releaseLifecycleErr = process.ParseProcessYAML(workflows.MustRead("release-lifecycle"))
	})
	return releaseLifecycleDef, releaseLifecycleErr
}

// Release-transition gate-evidence builders and gate runners live in
// storage_handler_release_transitions.go to keep this file focused on
// CRUD handlers; that file imports the same plangate / releasegate /
// pluginreview / workflow symbols.

func handleDeleteRelease(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req releaseGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid delete release params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if err := store.DeleteRelease(ctx, req.ID); err != nil {
			return nil, mapStoreError(err, "release")
		}
		return json.Marshal(nil)
	}
}

// --- Task handlers ---

func handleListTasks(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var filter storage.TaskFilter
		if err := decodeListFilter(params, &filter); err != nil {
			return nil, err
		}
		resolved, ids, err := resolveStorageScope(ctx, store, params)
		if err != nil {
			return nil, err
		}
		filter.ProjectIDs = ids
		tasks, err := store.ListTasks(ctx, filter)
		if err != nil {
			return nil, mapStoreError(err, "task")
		}
		return scopedListEnvelope(tasks, resolved, filter)
	}
}

func handleGetTask(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid get task params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		task, err := store.GetTask(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "task")
		}
		return json.Marshal(task)
	}
}

// withLegacyTaskReleaseWriter retains the old storage wire shape while
// admitting membership changes inside the same transaction as their effects.
func withLegacyTaskReleaseWriter(ctx context.Context, store storage.Store, dest *string, write func(storage.Store) error) error {
	if dest == nil || strings.TrimSpace(*dest) == "" {
		return write(store)
	}
	return store.WithTx(ctx, func(tx storage.Store) error {
		return write(tx)
	})
}

func handleCreateTask(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create task params: %v", err)}
		}
		var task *model.Task
		err := withLegacyTaskReleaseWriter(ctx, store, &req.Body.ReleaseID, func(tx storage.Store) error {
			if err := taskpolicy.CheckReleaseAddition(ctx, tx, "", req.Body.ReleaseID, taskaudit.ApprovalPair{}, false); err != nil {
				return err
			}
			var err error
			task, err = tx.CreateTask(ctx, req.Body)
			return err
		})
		if err != nil {
			return nil, mapStoreError(err, "task")
		}
		return json.Marshal(task)
	}
}

func handleUpdateTask(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskUpdateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid update task params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if req.Body.Status != nil || req.Body.ClaimedBy != nil || req.Body.ClaimedAt != nil || req.Body.CompletedAt != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "task lifecycle fields require update_lifecycle"}
		}
		patch := req.Body.UpdateTaskData
		var task *model.Task
		err := withLegacyTaskReleaseWriter(ctx, store, patch.ReleaseID, func(tx storage.Store) error {
			patch.ExpectedUpdatedAt = req.Body.ExpectedUpdatedAt
			hasDestination := patch.ReleaseID != nil && strings.TrimSpace(*patch.ReleaseID) != ""
			if hasDestination || patch.ExpectedUpdatedAt == nil {
				current, err := tx.GetTask(ctx, req.ID)
				if err != nil {
					return err
				}
				if patch.ExpectedUpdatedAt != nil && !patch.ExpectedUpdatedAt.Equal(current.UpdatedAt) {
					return fmt.Errorf("task %s: %w", req.ID, model.ErrConflict)
				}
				patch.ExpectedUpdatedAt = &current.UpdatedAt
				if hasDestination {
					if err := taskpolicy.CheckReleaseAddition(ctx, tx, current.ReleaseID, *patch.ReleaseID, taskaudit.ApprovalPair{}, false); err != nil {
						return err
					}
				}
			}
			var err error
			task, err = tx.UpdateTask(ctx, req.ID, patch)
			return err
		})
		if err != nil {
			return nil, mapStoreError(err, "task")
		}
		return json.Marshal(task)
	}
}

func handleUpdateTaskLifecycle(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskUpdateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid update task lifecycle params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		lifecycleStore, ok := store.(storage.TaskLifecycleStore)
		if !ok {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "task lifecycle updates are unsupported"}
		}
		task, err := lifecycleStore.UpdateTaskLifecycle(ctx, req.ID, handlerTaskLifecycleUpdate{
			status:            req.Body.Status,
			claimedBy:         req.Body.ClaimedBy,
			claimedAt:         req.Body.ClaimedAt,
			completedAt:       req.Body.CompletedAt,
			assignedTo:        req.Body.AssignedTo,
			expectedUpdatedAt: req.Body.ExpectedUpdatedAt,
		})
		if err != nil {
			return nil, mapStoreError(err, "task")
		}
		return json.Marshal(task)
	}
}

func handleDeleteTask(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid delete task params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if err := store.DeleteTask(ctx, req.ID); err != nil {
			return nil, mapStoreError(err, "task")
		}
		return json.Marshal(nil)
	}
}

func handleClaimTask(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Entity string `json:"entity"`
			ID     string `json:"id"`
			Body   struct {
				AgentID           string  `json:"agent_id"`
				ExpectedUpdatedAt *string `json:"expected_updated_at,omitempty"`
			} `json:"body"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid claim params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if req.Body.AgentID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: agent_id"}
		}
		var expectedUA *time.Time
		if req.Body.ExpectedUpdatedAt != nil {
			t, err := time.Parse(time.RFC3339Nano, *req.Body.ExpectedUpdatedAt)
			if err != nil {
				return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid expected_updated_at: %v", err)}
			}
			expectedUA = &t
		}
		lifecycleStore, ok := store.(storage.TaskLifecycleStore)
		if !ok {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "task lifecycle updates are unsupported"}
		}
		task, err := lifecycleStore.ClaimTaskLifecycle(ctx, req.ID, req.Body.AgentID, expectedUA)
		if err != nil {
			return nil, mapStoreError(err, "task")
		}
		return json.Marshal(task)
	}
}

func handleBatchUpdateTasks(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskBatchUpdateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid batch update tasks params: %v", err)}
		}
		// When the host's shared batchupdate runner has captured row
		// IDs for the post-status data-update step, route directly to
		// the storage layer. The captured IDs have already passed full
		// service-layer validation (target status, per-task transition,
		// batch size cap, priority/EH bounds) on the host side;
		// re-running the service-layer BatchUpdate here would either
		// drop the IDs (since the public BatchUpdate→batchupdate.Run
		// path does not forward IDs) or re-trigger validation that has
		// already passed. The host has also stripped Status from the
		// update before sending, so this is a pure data update on the
		// storage layer — exactly what BatchUpdateTasks handles.
		// Without this short-circuit, plugin-backed host BatchUpdate
		// calls would transition rows and then drop the data-update
		// step (rejected as "empty filter" by the re-entered runner),
		// leaving the rows status-updated but data-unchanged.
		if len(req.Filter.IDs) > 0 {
			var affected int
			err := withLegacyTaskReleaseWriter(ctx, store, req.Update.ReleaseID, func(tx storage.Store) error {
				if err := taskservice.CheckBatchReleaseAddition(ctx, tx, req.Filter, req.Update.ReleaseID); err != nil {
					return err
				}
				var err error
				affected, err = tx.BatchUpdateTasks(ctx, req.Filter, req.Update)
				return err
			})
			if err != nil {
				return nil, mapStoreError(err, "task")
			}
			return json.Marshal(struct {
				Affected int `json:"affected"`
			}{Affected: affected})
		}
		affected, err := taskservice.NewTaskService(taskservice.DepsFromFullStore(store)).BatchUpdate(ctx, req.Filter, req.Update, true)
		if err != nil {
			return nil, mapStoreError(err, "task")
		}
		return json.Marshal(struct {
			Affected int `json:"affected"`
		}{Affected: affected})
	}
}

// --- Design handlers ---

func handleListDesigns(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var filter storage.DesignFilter
		if err := decodeListFilter(params, &filter); err != nil {
			return nil, err
		}
		resolved, ids, err := resolveStorageScope(ctx, store, params)
		if err != nil {
			return nil, err
		}
		filter.ProjectIDs = ids
		designs, err := store.ListDesigns(ctx, filter)
		if err != nil {
			return nil, mapStoreError(err, "design")
		}
		return scopedListEnvelope(designs, resolved, filter)
	}
}

func handleGetDesign(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req designGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid get design params: %v", err)}
		}

		// If a filter with task_id is provided (and no ID), route to GetDesignByTaskID.
		if req.ID == "" && len(req.Filter) > 0 {
			var f designFilterTaskID
			if err := json.Unmarshal(req.Filter, &f); err == nil && f.TaskID != "" {
				design, err := store.GetDesignByTaskID(ctx, f.TaskID)
				if err != nil {
					return nil, mapStoreError(err, "design")
				}
				return json.Marshal(design)
			}
		}

		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id or filter.task_id"}
		}
		design, err := store.GetDesign(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "design")
		}
		return json.Marshal(design)
	}
}

func handleCreateDesign(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req designCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create design params: %v", err)}
		}
		design, err := store.CreateDesign(ctx, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "design")
		}
		return json.Marshal(design)
	}
}

// runDesignTransition maps the shared design-transition runner's refusals
// onto the storage protocol's error envelope.
func runDesignTransition(ctx context.Context, store storage.Store, current *model.Design, newStatus string) error {
	err := designtransition.Run(ctx, designapproval.PortsFromStore(store), current, newStatus)
	var failure *designtransition.Failure
	var blocked *designtransition.Blocked
	switch {
	case err == nil:
		return nil
	case errors.As(err, &failure):
		return &ProtocolError{Code: "GATE_FAILED", Message: failure.Error()}
	case errors.As(err, &blocked):
		return &ProtocolError{Code: "GATE_BLOCKED", Message: blocked.Error()}
	default:
		return mapStoreError(err, "design")
	}
}

func handleDeleteDesign(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req designGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid delete design params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if err := store.DeleteDesign(ctx, req.ID); err != nil {
			return nil, mapStoreError(err, "design")
		}
		return json.Marshal(nil)
	}
}
