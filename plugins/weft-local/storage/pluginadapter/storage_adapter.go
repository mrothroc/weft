package pluginadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// StorageAdapter implements storage.Store by routing all operations through
// the plugin system's ComponentRouter. Each Store method call is translated
// into a plugin protocol Request with component="storage", dispatched via
// RouteStorage, and the Response is deserialized back into the expected type.
//
// This enables any plugin providing a "storage" component (e.g., an installed
// cloud storage plugin) to serve as a storage backend through the same interface used by SQLite
// and BFF stores. Package-level deprecation notice in doc.go applies.
type StorageAdapter struct {
	router *plugin.ComponentRouter
	client *storageclient.Client
}

// Compile-time check that StorageAdapter implements storage.Store.
var _ storage.Store = (*StorageAdapter)(nil)

// NewStorageAdapter creates a StorageAdapter backed by the given ComponentRouter.
func NewStorageAdapter(router *plugin.ComponentRouter) *StorageAdapter {
	return &StorageAdapter{
		router: router,
		client: storageclient.New(router),
	}
}

// isConflictError returns true if the error indicates a conflict.
func isConflictError(err error) bool {
	return errors.Is(err, model.ErrConflict)
}

// --- helper methods ---

// send builds a plugin Request, routes it through the storage component,
// and returns the raw JSON result. It returns the protocol error if the
// plugin responds with an error.
func (s *StorageAdapter) send(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	result, protocolErr, err := s.client.Route(ctx, method, payload)
	if err != nil {
		return nil, err
	}
	if protocolErr != nil {
		return nil, storageclient.MapProtocolError(protocolErr)
	}
	return result, nil
}

// sendAndDecode sends a request and decodes the result into dest.
func (s *StorageAdapter) sendAndDecode(ctx context.Context, method string, payload any, dest any) error {
	result, err := s.send(ctx, method, payload)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(result, dest); err != nil {
		return fmt.Errorf("decoding storage response: %w", err)
	}
	return nil
}

// sendListAndDecode sends a list request and decodes the result into dest.
// The BFF returns list payloads as {"items":[...], "pagination":{...}}.
// This method unwraps the "items" field before decoding into dest (a slice).
func (s *StorageAdapter) sendListAndDecode(ctx context.Context, method string, payload any, dest any) error {
	result, err := s.send(ctx, method, payload)
	if err != nil {
		return err
	}
	return s.client.DecodeList(result, dest)
}

// SendRaw dispatches a storage entity protocol request and returns the raw
// JSON result. This is useful for entity types that don't have model types
// defined in the weft codebase (e.g., workspaces managed by the cloud plugin).
func (s *StorageAdapter) SendRaw(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	return s.send(ctx, method, payload)
}

// normalizeStatusTransitionFields decodes status transition lists from either
// the current weft field names or legacy BFF field names.
func normalizeStatusTransitionFields(data json.RawMessage) ([]model.StatusTransition, error) {
	type transitionWire struct {
		ID         string    `json:"id"`
		TaskID     string    `json:"task_id"`
		FromStatus string    `json:"from_status"`
		ToStatus   string    `json:"to_status"`
		ChangedBy  string    `json:"changed_by"`
		Reason     string    `json:"reason"`
		ChangedAt  time.Time `json:"changed_at"`
		OldStatus  string    `json:"old_status"`
		NewStatus  string    `json:"new_status"`
		OldReason  string    `json:"change_reason"`
		CreatedAt  time.Time `json:"created_at"`
	}

	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return []model.StatusTransition{}, nil
	}

	var wire []transitionWire
	if data[0] == '{' {
		var envelope struct {
			Items             json.RawMessage `json:"items"`
			Data              json.RawMessage `json:"data"`
			StatusTransitions json.RawMessage `json:"status_transitions"`
			Transitions       json.RawMessage `json:"transitions"`
		}
		if err := json.Unmarshal(data, &envelope); err == nil {
			for _, nested := range []json.RawMessage{
				envelope.Items,
				envelope.Data,
				envelope.StatusTransitions,
				envelope.Transitions,
			} {
				if len(nested) > 0 {
					return normalizeStatusTransitionFields(nested)
				}
			}
		}

		// An empty object ({}) is not a transition — it carries no fields. Treat
		// it as an empty list rather than synthesizing one all-zero-valued
		// transition, which a downstream caller would mistake for a real row.
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(data, &probe); err == nil && len(probe) == 0 {
			return []model.StatusTransition{}, nil
		}

		var single transitionWire
		if err := json.Unmarshal(data, &single); err != nil {
			return nil, err
		}
		// Construct the single-element slice directly rather than
		// round-tripping through Marshal/Unmarshal.
		wire = []transitionWire{single}
	} else {
		if err := json.Unmarshal(data, &wire); err != nil {
			return nil, err
		}
	}

	result := make([]model.StatusTransition, 0, len(wire))
	for _, item := range wire {
		fromStatus := item.FromStatus
		if fromStatus == "" {
			fromStatus = item.OldStatus
		}
		toStatus := item.ToStatus
		if toStatus == "" {
			toStatus = item.NewStatus
		}
		reason := item.Reason
		if reason == "" {
			reason = item.OldReason
		}
		changedAt := item.ChangedAt
		if changedAt.IsZero() {
			changedAt = item.CreatedAt
		}

		result = append(result, model.StatusTransition{
			ID:         item.ID,
			TaskID:     item.TaskID,
			FromStatus: fromStatus,
			ToStatus:   toStatus,
			ChangedBy:  item.ChangedBy,
			Reason:     reason,
			ChangedAt:  changedAt,
		})
	}

	return result, nil
}

// normalizeTaskClaimFields ensures that claimed_by is populated for tasks in
// claimed or in_progress status. The BFF does not have a separate claimed_by
// field — it uses assigned_to_agent for both assignment and claim ownership.
// When a task is claimed via UpdateTask, the BFF stores the agent in
// assigned_to_agent but ignores claimed_by. This function copies assigned_to
// into claimed_by when the task is in a claimed state and claimed_by is empty.
func normalizeTaskClaimFields(task *model.Task) {
	if task == nil {
		return
	}
	if task.ClaimedBy == "" && task.AssignedTo != "" {
		if task.Status == model.TaskStatusClaimed || task.Status == model.TaskStatusInProgress {
			task.ClaimedBy = task.AssignedTo
		}
	}
}

// --- entity request types ---

// entityRequest is the unexported alias retained for backward compatibility
// with existing storage adapter methods.
type entityRequest = plugin.EntityRequest

// --- ProjectStore ---

func (s *StorageAdapter) ListProjects(ctx context.Context, f storage.ProjectFilter) ([]model.Project, error) {
	var result []model.Project
	err := s.sendListAndDecode(ctx, "list", entityRequest{Entity: "projects", Filter: f}, &result)
	return result, err
}

func (s *StorageAdapter) GetProject(ctx context.Context, id string) (*model.Project, error) {
	var result model.Project
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "projects", ID: id}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) CreateProject(ctx context.Context, p model.CreateProject) (*model.Project, error) {
	var result model.Project
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "projects", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) UpdateProject(ctx context.Context, id string, p model.UpdateProject) (*model.Project, error) {
	var result model.Project
	err := s.sendAndDecode(ctx, "update", entityRequest{Entity: "projects", ID: id, Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) DeleteProject(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "projects", ID: id})
	return err
}

// --- ReleaseStore ---

func (s *StorageAdapter) ListReleases(ctx context.Context, f storage.ReleaseFilter) ([]model.Release, error) {
	project, empty, err := wireProject(f.ProjectID, f.ProjectIDs)
	if err != nil {
		return nil, err
	}
	if empty {
		return []model.Release{}, nil
	}
	f.ProjectID = project
	var result []model.Release
	err = s.sendListAndDecode(ctx, "list", entityRequest{Entity: "releases", Filter: struct {
		storage.ReleaseFilter
		AllProjects bool `json:"all_projects,omitempty"`
	}{f, f.ProjectID == ""}}, &result)
	return result, err
}

func (s *StorageAdapter) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	var result model.Release
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "releases", ID: id}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) CreateRelease(ctx context.Context, p model.CreateRelease) (*model.Release, error) {
	var result model.Release
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "releases", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	var result model.Release
	// storage.ReleaseStore exposes only model.UpdateRelease here. The
	// deploy-gate operator intent fields live beside body on the storage
	// protocol envelope, so this generic adapter cannot forward Force,
	// AllowSkipCodeReview, Operator, or BypassReason without changing that
	// interface.
	err := s.sendAndDecode(ctx, "update", entityRequest{Entity: "releases", ID: id, Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) DeleteRelease(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "releases", ID: id})
	return err
}

// --- EpicStore ---

func (s *StorageAdapter) ListEpics(ctx context.Context, f storage.EpicFilter) ([]model.Epic, error) {
	project, empty, err := wireProject(f.ProjectID, f.ProjectIDs)
	if err != nil {
		return nil, err
	}
	if empty {
		return []model.Epic{}, nil
	}
	f.ProjectID = project
	var result []model.Epic
	err = s.sendListAndDecode(ctx, "list", entityRequest{Entity: "epics", Filter: struct {
		storage.EpicFilter
		AllProjects bool `json:"all_projects,omitempty"`
	}{f, f.ProjectID == ""}}, &result)
	return result, err
}

func (s *StorageAdapter) GetEpic(ctx context.Context, id string) (*model.Epic, error) {
	var result model.Epic
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "epics", ID: id}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) CreateEpic(ctx context.Context, p model.CreateEpic) (*model.Epic, error) {
	var result model.Epic
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "epics", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) UpdateEpic(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error) {
	var result model.Epic
	err := s.sendAndDecode(ctx, "update", entityRequest{Entity: "epics", ID: id, Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) DeleteEpic(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "epics", ID: id})
	return err
}

// --- JourneyStore ---

func (s *StorageAdapter) ListJourneys(ctx context.Context, f storage.JourneyFilter) ([]model.Journey, error) {
	project, empty, err := wireProject(f.ProjectID, f.ProjectIDs)
	if err != nil {
		return nil, err
	}
	if empty {
		return []model.Journey{}, nil
	}
	f.ProjectID = project
	var result []model.Journey
	err = s.sendListAndDecode(ctx, "list", entityRequest{Entity: "journeys", Filter: struct {
		storage.JourneyFilter
		AllProjects bool `json:"all_projects,omitempty"`
	}{f, f.ProjectID == ""}}, &result)
	return result, err
}

func (s *StorageAdapter) GetJourney(ctx context.Context, id string) (*model.Journey, error) {
	var result model.Journey
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "journeys", ID: id}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) CreateJourney(ctx context.Context, p model.CreateJourney) (*model.Journey, error) {
	var result model.Journey
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "journeys", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) UpdateJourney(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error) {
	var result model.Journey
	err := s.sendAndDecode(ctx, "update", entityRequest{Entity: "journeys", ID: id, Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) DeleteJourney(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "journeys", ID: id})
	return err
}

// --- TaskStore ---

func (s *StorageAdapter) ListTasks(ctx context.Context, f storage.TaskFilter) ([]model.Task, error) {
	project, empty, err := wireProject(f.ProjectID, f.ProjectIDs)
	if err != nil {
		return nil, err
	}
	if empty {
		return []model.Task{}, nil
	}
	f.ProjectID = project
	var result []model.Task
	err = s.sendListAndDecode(ctx, "list", entityRequest{Entity: "tasks", Filter: struct {
		storage.TaskFilter
		AllProjects bool `json:"all_projects,omitempty"`
	}{f, f.ProjectID == ""}}, &result)
	for i := range result {
		normalizeTaskClaimFields(&result[i])
	}
	return result, err
}

// ListTasksForReleases fans out one ListTasks RPC per release ID over the
// component-router transport. The storage component protocol exposes only the
// single-release "list" op (no release-set filter on the wire), and this
// adapter is a deprecated cross-process bridge that the SDLC queue frontier
// does NOT use (the frontier runs in-process against the concrete SQLite
// store, which serves the batched IN-clause query). The loop here preserves
// correctness without a protocol extension; the O(1)-round-trip optimization
// lands on the in-process SQLite path that the frontier actually exercises.
// Duplicate IDs are de-duplicated so a repeated release is not queried twice.
func (s *StorageAdapter) ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error) {
	if len(releaseIDs) == 0 {
		return []model.Task{}, nil
	}
	seen := make(map[string]struct{}, len(releaseIDs))
	out := make([]model.Task, 0, len(releaseIDs))
	for _, id := range releaseIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		tasks, err := s.ListTasks(ctx, storage.TaskFilter{ReleaseID: id})
		if err != nil {
			return nil, err
		}
		out = append(out, tasks...)
	}
	return out, nil
}

func (s *StorageAdapter) CountReleaseTasksByStatus(ctx context.Context, releaseID string) (map[model.TaskStatus]int, error) {
	if releaseID == "" {
		return map[model.TaskStatus]int{}, nil
	}
	// Request the full release over the existing storage list operation.
	raw, err := s.send(ctx, "list", entityRequest{Entity: "tasks", Filter: map[string]any{
		"release_id": releaseID, "all_projects": true,
	}})
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Pagination struct {
			HasMore bool `json:"has_more"`
			Offset  int  `json:"offset"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && (envelope.Pagination.HasMore || envelope.Pagination.Offset > 0) {
		return nil, fmt.Errorf("cannot count release tasks from a partial storage response: %w", model.ErrServiceUnavailable)
	}
	var tasks []model.Task
	if err := s.client.DecodeList(raw, &tasks); err != nil {
		return nil, err
	}
	counts := make(map[model.TaskStatus]int)
	for _, task := range tasks {
		counts[task.Status]++
	}
	return counts, nil
}

func (s *StorageAdapter) GetTask(ctx context.Context, id string) (*model.Task, error) {
	var result model.Task
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "tasks", ID: id}, &result)
	if err != nil {
		return nil, err
	}
	normalizeTaskClaimFields(&result)
	return &result, nil
}

func (s *StorageAdapter) CreateTask(ctx context.Context, p model.CreateTask) (*model.Task, error) {
	var result model.Task
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "tasks", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	normalizeTaskClaimFields(&result)
	return &result, nil
}

func (s *StorageAdapter) UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error) {
	// OCC: when the caller passes ExpectedUpdatedAt, serialize it through to
	// the receiver so the storage layer's updated_at comparison covers the
	// full read-validate-write window across the IPC boundary. Mirrors the
	// update_lifecycle / claim wire format (RFC3339Nano).
	//
	// We cannot rely on the natural json.Marshal(p) path because
	// model.UpdateTaskData declares `ExpectedUpdatedAt *time.Time `json:"-"``
	// — the field is intentionally hidden from the OpenAPI/BFF body shape
	// but the IPC bridge needs to carry it as a sibling field on the body
	// envelope (same shape used by UpdateTaskLifecycle and ClaimTaskLifecycle).
	// Without this explicit hand-marshal, the field is silently dropped at
	// the wire boundary and concurrent data-writers clobber each other even
	// when the caller asked for OCC. The receiver's taskUpdateBody.UnmarshalJSON
	// (storage_handler_releases.go) parses expected_updated_at into the
	// embedded UpdateTaskData.ExpectedUpdatedAt so the storage layer sees
	// the OCC token via its existing read path.
	body, err := marshalBodyWithExpectedUpdatedAt(p, p.ExpectedUpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("marshaling update task body: %w", err)
	}
	var result model.Task
	if err := s.sendAndDecode(ctx, "update", entityRequest{Entity: "tasks", ID: id, Body: body}, &result); err != nil {
		return nil, err
	}
	normalizeTaskClaimFields(&result)
	return &result, nil
}

func (s *StorageAdapter) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	body := map[string]any{}
	if v := p.Status(); v != nil {
		body["status"] = *v
	}
	if v := p.ClaimedBy(); v != nil {
		body["claimed_by"] = *v
	}
	if v := p.AssignedTo(); v != nil {
		body["assigned_to"] = *v
	}
	if v := p.ClaimedAt(); v != nil {
		body["claimed_at"] = *v
	}
	if v := p.CompletedAt(); v != nil {
		body["completed_at"] = *v
	}
	// OCC: when the caller passes ExpectedUpdatedAt, serialize it through to
	// the receiver so the storage layer's updated_at comparison covers the
	// full read-validate-write window across the IPC boundary. Mirrors the
	// ClaimTaskLifecycle wire format (RFC3339Nano). Without this, the patch
	// arrives at the receiver with no OCC token and concurrent lifecycle
	// writers silently clobber each other.
	if v := p.ExpectedUpdatedAt(); v != nil {
		// timefmt-format-allow: OCC token on the update_lifecycle IPC wire body; parsed back, never a lexically ordered column
		body["expected_updated_at"] = v.Format(time.RFC3339Nano)
	}
	var result model.Task
	err := s.sendAndDecode(ctx, "update_lifecycle", entityRequest{Entity: "tasks", ID: id, Body: body}, &result)
	if err != nil {
		return nil, err
	}
	normalizeTaskClaimFields(&result)
	return &result, nil
}

// UpdateTaskLifecycleWithAudit refuses before any RPC. This dormant adapter's
// WithTx is a callback, NOT a transaction, and the remote protocol has no
// negotiated atomic-history operation. Two round-trips cannot honor this port.
func (s *StorageAdapter) UpdateTaskLifecycleWithAudit(_ context.Context, _ string, p storage.AuditedTaskLifecycleUpdate) (*model.Task, error) {
	if receipt := p.LifecycleAudit().StatusHistoryRecorded; receipt != nil {
		*receipt = false
	}
	return nil, fmt.Errorf("plugin storage does not support atomic lifecycle history: %w", model.ErrInvalid)
}

func (s *StorageAdapter) ClaimTaskLifecycle(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error) {
	if strings.TrimSpace(agentID) == "" {
		return nil, fmt.Errorf("agent_id is required: %w", model.ErrInvalid)
	}
	body := map[string]string{"agent_id": agentID}
	if expectedUpdatedAt != nil {
		// timefmt-format-allow: OCC token on the claim IPC wire body; parsed back, never a lexically ordered column
		body["expected_updated_at"] = expectedUpdatedAt.Format(time.RFC3339Nano)
	}
	var result model.Task
	err := s.sendAndDecode(ctx, "claim", entityRequest{
		Entity: "tasks",
		ID:     taskID,
		Body:   body,
	}, &result)
	if err != nil {
		return nil, err
	}
	normalizeTaskClaimFields(&result)
	return &result, nil
}

func (s *StorageAdapter) DeleteTask(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "tasks", ID: id})
	return err
}

// batchUpdateRequest is the request payload for batch task updates.
type batchUpdateRequest struct {
	Entity string                `json:"entity"`
	Filter model.BatchTaskFilter `json:"filter"`
	Update model.BatchTaskUpdate `json:"update"`
}

func (s *StorageAdapter) BatchUpdateTasks(ctx context.Context, filter model.BatchTaskFilter, update model.BatchTaskUpdate) (int, error) {
	var result struct {
		Affected int `json:"affected"`
	}
	err := s.sendAndDecode(ctx, "batch_update", batchUpdateRequest{
		Entity: "tasks",
		Filter: filter,
		Update: update,
	}, &result)
	return result.Affected, err
}

// --- TaskDependencyStore ---

func (s *StorageAdapter) CreateTaskDependency(ctx context.Context, p model.CreateTaskDependency) (*model.TaskDependency, error) {
	var result model.TaskDependency
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "task_dependencies", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) DeleteTaskDependency(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "task_dependencies", ID: id})
	return err
}

func (s *StorageAdapter) ListTaskDependencies(ctx context.Context, f storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	var result []model.TaskDependency
	err := s.sendListAndDecode(ctx, "list", entityRequest{Entity: "task_dependencies", Filter: f}, &result)
	return result, err
}

// cycleCheckRequest is the request payload for dependency cycle detection.
type cycleCheckPayload struct {
	Entity          string `json:"entity"`
	TaskID          string `json:"task_id"`
	DependsOnTaskID string `json:"depends_on_task_id"`
}

func (s *StorageAdapter) HasTaskDependencyCycle(ctx context.Context, taskID, dependsOnTaskID string) (bool, error) {
	var result struct {
		HasCycle bool `json:"has_cycle"`
	}
	err := s.sendAndDecode(ctx, "check_cycle", cycleCheckPayload{
		Entity:          "task_dependencies",
		TaskID:          taskID,
		DependsOnTaskID: dependsOnTaskID,
	}, &result)
	return result.HasCycle, err
}

// --- ReleaseDependencyStore ---

func (s *StorageAdapter) CreateReleaseDependency(ctx context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	var result model.ReleaseDependency
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "release_dependencies", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) DeleteReleaseDependency(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "release_dependencies", ID: id})
	return err
}

func (s *StorageAdapter) ListReleaseDependencies(ctx context.Context, f storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	var result []model.ReleaseDependency
	err := s.sendListAndDecode(ctx, "list", entityRequest{Entity: "release_dependencies", Filter: f}, &result)
	return result, err
}

type releaseCycleCheckPayload struct {
	Entity             string `json:"entity"`
	ReleaseID          string `json:"release_id"`
	DependsOnReleaseID string `json:"depends_on_release_id"`
}

func (s *StorageAdapter) HasReleaseDependencyCycle(ctx context.Context, releaseID, dependsOnReleaseID string) (bool, error) {
	var result struct {
		HasCycle bool `json:"has_cycle"`
	}
	err := s.sendAndDecode(ctx, "check_cycle", releaseCycleCheckPayload{
		Entity:             "release_dependencies",
		ReleaseID:          releaseID,
		DependsOnReleaseID: dependsOnReleaseID,
	}, &result)
	return result.HasCycle, err
}

// --- StatusLogStore ---

func (s *StorageAdapter) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	var result model.StatusTransition
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "status_transitions", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) ListStatusTransitions(ctx context.Context, f storage.StatusLogFilter) ([]model.StatusTransition, error) {
	raw, err := s.send(ctx, "list", entityRequest{Entity: "status_transitions", Filter: f})
	if err != nil {
		return nil, err
	}

	// normalizeStatusTransitionFields already unwraps the {"data": ...} envelope
	// (along with items/status_transitions/transitions and a bare array), so
	// pass the raw response straight through rather than peeling "data" twice.
	result, err := normalizeStatusTransitionFields(raw)
	if err != nil {
		return nil, fmt.Errorf("decoding status transitions: %w", err)
	}
	return result, nil
}

// --- AgentStore ---

// agentCreateBody is the body for creating an agent via the BFF.
type agentCreateBody struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

func (s *StorageAdapter) GetOrCreateAgent(ctx context.Context, name string) (*model.Agent, error) {
	// Try to create the agent first. BFF requires "name" and "type" fields.
	var result model.Agent
	err := s.sendAndDecode(ctx, "create", entityRequest{
		Entity: "agents",
		Body:   agentCreateBody{Name: name, Type: "autonomous"},
	}, &result)
	if err == nil {
		return &result, nil
	}

	// If creation fails with 409 (already exists), fetch by name.
	if isConflictError(err) {
		return s.GetAgent(ctx, name)
	}
	return nil, err
}

func (s *StorageAdapter) UpdateAgentLastSeen(ctx context.Context, name string) error {
	// Get the agent first to resolve the ID, then update.
	agent, err := s.GetAgent(ctx, name)
	if err != nil {
		return err
	}
	_, err = s.send(ctx, "update", entityRequest{
		Entity: "agents",
		ID:     agent.ID,
		Body:   map[string]any{"last_seen": "now"},
	})
	return err
}

func (s *StorageAdapter) IncrementAgentTasksCompleted(ctx context.Context, name string) error {
	// Use a dedicated increment_tasks_completed action so the handler can
	// perform an atomic SQL increment (tasks_completed = tasks_completed + 1)
	// without a read-modify-write race.
	_, err := s.send(ctx, "increment_tasks_completed", entityRequest{
		Entity: "agents",
		Body:   map[string]any{"name": name},
	})
	return err
}

func (s *StorageAdapter) GetAgent(ctx context.Context, name string) (*model.Agent, error) {
	// Use list with name filter to find agents by name.
	var agents []model.Agent
	err := s.sendListAndDecode(ctx, "list", entityRequest{
		Entity: "agents",
		Filter: map[string]string{"name": name},
	}, &agents)
	if err != nil {
		return nil, err
	}
	if len(agents) == 0 {
		return nil, fmt.Errorf("agent %q: %w", name, model.ErrNotFound)
	}
	return &agents[0], nil
}

func (s *StorageAdapter) GetAgentByID(ctx context.Context, id string) (*model.Agent, error) {
	var agent model.Agent
	err := s.sendAndDecode(ctx, "get", entityRequest{
		Entity: "agents",
		ID:     id,
	}, &agent)
	if err != nil {
		return nil, err
	}
	return &agent, nil
}

func (s *StorageAdapter) ListAgents(ctx context.Context) ([]model.Agent, error) {
	var result []model.Agent
	err := s.sendListAndDecode(ctx, "list", entityRequest{Entity: "agents"}, &result)
	return result, err
}

// --- TaskProgressStore ---

func (s *StorageAdapter) CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error) {
	var result model.TaskProgress
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "task_progress", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) ListTaskProgress(ctx context.Context, f storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	var result []model.TaskProgress
	err := s.sendListAndDecode(ctx, "list", entityRequest{Entity: "task_progress", Filter: f}, &result)
	return result, err
}

// --- WorkLogStore ---

func (s *StorageAdapter) CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error) {
	var result model.WorkLog
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "work_logs", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) ListWorkLogs(ctx context.Context, f storage.WorkLogFilter) ([]model.WorkLog, error) {
	var result []model.WorkLog
	err := s.sendListAndDecode(ctx, "list", entityRequest{Entity: "work_logs", Filter: f}, &result)
	return result, err
}

// --- WorkSessionStore methods live in storage_adapter_work_sessions.go to
// keep this file under the per-file line cap. The wire contract is
// documented at the top of that file.

// --- Transaction and lifecycle ---

// WithTx executes fn with the adapter itself. Plugin storage does not support
// client-side transactions — the remote backend manages transaction semantics.
func (s *StorageAdapter) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return fn(s)
}

// WithReadTx and WithOptimisticTx run fn with the adapter itself, for the same
// reason as WithTx: the remote backend owns transaction semantics.
func (s *StorageAdapter) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	return fn(s)
}

func (s *StorageAdapter) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	return fn(s)
}

// Close is a no-op. The underlying transport lifecycle is managed by
// the PluginManager, not the storage adapter.
func (s *StorageAdapter) Close() error {
	return nil
}
