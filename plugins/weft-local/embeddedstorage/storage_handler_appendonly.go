package embeddedstorage

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// registerAppendOnlyHandlers registers handlers for ReviewResult,
// StatusTransition, TaskProgress, WorkLog, and Agent entities.
func registerAppendOnlyHandlers(d *storageDispatcher, store storage.Store) {
	// --- Review Results (create, get, list) ---
	d.register("create", "review_results", createReviewResultHandler(store))
	d.register("begin_release_code_review", "review_results", beginReleaseCodeReviewHandler(store))
	d.register("complete_release_code_review", "review_results", completeReleaseCodeReviewHandler(store))
	d.register("get", "review_results", getReviewResultHandler(store))
	d.register("list", "review_results", listReviewResultsHandler(store))

	// --- Status Transitions (create, list) ---
	d.register("create", "status_transitions", createStatusTransitionHandler(store))
	d.register("list", "status_transitions", listStatusTransitionsHandler(store))

	// --- Task Progress (create, list) ---
	d.register("create", "task_progress", createTaskProgressHandler(store))
	d.register("list", "task_progress", listTaskProgressHandler(store))

	// --- Work Logs (create, list) ---
	d.register("create", "work_logs", createWorkLogHandler(store))
	d.register("list", "work_logs", listWorkLogsHandler(store))

	// --- Agents (create, list, get, update, increment_tasks_completed) ---
	d.register("create", "agents", createAgentHandler(store))
	d.register("list", "agents", listAgentsHandler(store))
	d.register("get", "agents", getAgentHandler(store))
	d.register("update", "agents", updateAgentHandler(store))
	d.register("increment_tasks_completed", "agents", incrementAgentTasksCompletedHandler(store))
}

// --- Review Results ---

// reviewResultCreateRequest is the envelope for creating a review result.
type reviewResultCreateRequest struct {
	Entity string                   `json:"entity"`
	Body   model.CreateReviewResult `json:"body"`
}

// reviewResultGetRequest is the envelope for getting a review result by ID.
type reviewResultGetRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

// reviewResultListRequest is the envelope for listing review results.
type reviewResultListRequest struct {
	Entity string                     `json:"entity"`
	Filter storage.ReviewResultFilter `json:"filter"`
}

func createReviewResultHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req reviewResultCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create review_results params: %v", err)}
		}
		if req.Body.ReleaseID != "" && req.Body.ReviewType == model.ReviewTypeCode {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "release code reviews require begin_release_code_review and complete_release_code_review"}
		}
		if req.Body.HasTaskCodeEvidence() {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "task code review evidence must be recorded by code review"}
		}
		result, err := store.CreateReviewResult(ctx, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "review result")
		}
		return json.Marshal(result)
	}
}

func getReviewResultHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req reviewResultGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid get review_results params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		result, err := store.GetReviewResult(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "review result")
		}
		return json.Marshal(result)
	}
}

func listReviewResultsHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req reviewResultListRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid list review_results params: %v", err)}
		}
		results, err := store.ListReviewResults(ctx, req.Filter)
		if err != nil {
			return nil, mapStoreError(err, "review result")
		}
		return listEnvelope(results)
	}
}

// --- Status Transitions ---

// statusTransitionCreateRequest is the envelope for creating a status transition.
type statusTransitionCreateRequest struct {
	Entity string                       `json:"entity"`
	Body   model.CreateStatusTransition `json:"body"`
}

// statusTransitionListRequest is the envelope for listing status transitions.
type statusTransitionListRequest struct {
	Entity string                  `json:"entity"`
	Filter storage.StatusLogFilter `json:"filter"`
}

func createStatusTransitionHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req statusTransitionCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create status_transitions params: %v", err)}
		}
		result, err := store.CreateStatusTransition(ctx, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "status transition")
		}
		return json.Marshal(result)
	}
}

func listStatusTransitionsHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req statusTransitionListRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid list status_transitions params: %v", err)}
		}
		results, err := store.ListStatusTransitions(ctx, req.Filter)
		if err != nil {
			return nil, mapStoreError(err, "status transition")
		}
		return listEnvelope(results)
	}
}

// --- Task Progress ---

// taskProgressCreateRequest is the envelope for creating a task progress entry.
type taskProgressCreateRequest struct {
	Entity string                   `json:"entity"`
	Body   model.CreateTaskProgress `json:"body"`
}

// taskProgressListRequest is the envelope for listing task progress entries.
type taskProgressListRequest struct {
	Entity string                     `json:"entity"`
	Filter storage.TaskProgressFilter `json:"filter"`
}

func createTaskProgressHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskProgressCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create task_progress params: %v", err)}
		}
		result, err := store.CreateTaskProgress(ctx, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "task progress")
		}
		return json.Marshal(result)
	}
}

func listTaskProgressHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req taskProgressListRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid list task_progress params: %v", err)}
		}
		results, err := store.ListTaskProgress(ctx, req.Filter)
		if err != nil {
			return nil, mapStoreError(err, "task progress")
		}
		return listEnvelope(results)
	}
}

// --- Work Logs ---

// workLogCreateRequest is the envelope for creating a work log entry.
type workLogCreateRequest struct {
	Entity string              `json:"entity"`
	Body   model.CreateWorkLog `json:"body"`
}

// workLogListRequest is the envelope for listing work log entries.
type workLogListRequest struct {
	Entity string                `json:"entity"`
	Filter storage.WorkLogFilter `json:"filter"`
}

func createWorkLogHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req workLogCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create work_logs params: %v", err)}
		}
		result, err := store.CreateWorkLog(ctx, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "work log")
		}
		return json.Marshal(result)
	}
}

func listWorkLogsHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req workLogListRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid list work_logs params: %v", err)}
		}
		results, err := store.ListWorkLogs(ctx, req.Filter)
		if err != nil {
			return nil, mapStoreError(err, "work log")
		}
		return listEnvelope(results)
	}
}

// --- Agents ---

// agentCreateRequest is the envelope for creating/get-or-creating an agent.
// Maps to GetOrCreateAgent — the adapter sends {entity, body: {name, type}}.
type agentCreateRequest struct {
	Entity string `json:"entity"`
	Body   struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"body"`
}

// agentListRequest is the envelope for listing agents.
// May include a filter with a "name" field for GetAgent lookups.
type agentListRequest struct {
	Entity string            `json:"entity"`
	Filter map[string]string `json:"filter"`
}

// agentGetRequest is the envelope for getting an agent by ID.
type agentGetRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

// agentUpdateRequest is the envelope for updating an agent.
// The adapter sends {entity, id, body: {last_seen: "now"}} or
// {entity, id, body: {tasks_completed: N}}.
type agentUpdateRequest struct {
	Entity string         `json:"entity"`
	ID     string         `json:"id"`
	Body   map[string]any `json:"body"`
}

func createAgentHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req agentCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid create agents params: %v", err)}
		}
		if req.Body.Name == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: body.name"}
		}
		result, err := store.GetOrCreateAgent(ctx, req.Body.Name)
		if err != nil {
			return nil, mapStoreError(err, "agent")
		}
		return json.Marshal(result)
	}
}

func listAgentsHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req agentListRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid list agents params: %v", err)}
		}

		// If a name filter is provided, use GetAgent to find by name.
		if name := req.Filter["name"]; name != "" {
			agent, err := store.GetAgent(ctx, name)
			if err != nil {
				return nil, mapStoreError(err, "agent")
			}
			return listEnvelope([]*model.Agent{agent})
		}

		results, err := store.ListAgents(ctx)
		if err != nil {
			return nil, mapStoreError(err, "agent")
		}
		return listEnvelope(results)
	}
}

func getAgentHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req agentGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid get agents params: %v", err)}
		}
		if req.ID != "" {
			agent, err := store.GetAgentByID(ctx, req.ID)
			if err != nil {
				return nil, mapStoreError(err, "agent")
			}
			return json.Marshal(agent)
		}
		return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
	}
}

func updateAgentHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req agentUpdateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid update agents params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}

		// The adapter resolves the agent by name first to get the ID, then
		// sends an update with the ID. We need to find the agent by ID (name)
		// to get the actual name for the store methods which take name.
		//
		// The adapter sends the agent.ID field which comes from GetOrCreateAgent.
		// In SQLite, agent IDs are UUIDs, but the store interface uses name.
		// We need to resolve the name from the agent ID.

		// Determine the operation from the body fields.
		if _, ok := req.Body["last_seen"]; ok {
			// UpdateAgentLastSeen — the adapter looked up agent by name,
			// got agent.ID, and sent update with that ID.
			// We need to find the agent to get its name.
			agent, err := store.GetAgentByID(ctx, req.ID)
			if err != nil {
				return nil, mapStoreError(err, "agent")
			}
			if err := store.UpdateAgentLastSeen(ctx, agent.Name); err != nil {
				return nil, mapStoreError(err, "agent")
			}
			return json.Marshal(map[string]string{"status": "ok"})
		}

		if tc, ok := req.Body["tasks_completed"]; ok {
			// IncrementAgentTasksCompleted — but the adapter sends the new
			// count directly. The store method increments by 1, so we just
			// call it. However, for correctness with the adapter pattern
			// (which reads current count and sends count+1), we call
			// IncrementAgentTasksCompleted which also increments by 1.
			_ = tc
			agent, err := store.GetAgentByID(ctx, req.ID)
			if err != nil {
				return nil, mapStoreError(err, "agent")
			}
			if err := store.IncrementAgentTasksCompleted(ctx, agent.Name); err != nil {
				return nil, mapStoreError(err, "agent")
			}
			return json.Marshal(map[string]string{"status": "ok"})
		}

		return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "update agents requires body with 'last_seen' or 'tasks_completed'"}
	}
}

// incrementAgentTasksCompletedHandler handles the dedicated increment_tasks_completed
// action. Unlike the legacy update-with-tasks_completed path, this takes the agent
// name directly (no ID resolution needed) and performs an atomic SQL increment.
func incrementAgentTasksCompletedHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Entity string         `json:"entity"`
			Body   map[string]any `json:"body"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid increment_tasks_completed params: %v", err)}
		}
		name, _ := req.Body["name"].(string)
		if name == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: body.name"}
		}
		if err := store.IncrementAgentTasksCompleted(ctx, name); err != nil {
			return nil, mapStoreError(err, "agent")
		}
		return json.Marshal(map[string]string{"status": "ok"})
	}
}
