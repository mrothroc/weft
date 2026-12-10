package embeddedstorage

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// registerDependencyHandlers registers real handlers for TaskDependency and
// ReleaseDependency entities. Each handler unmarshals JSON params, calls the
// corresponding Store method, and marshals the result back to JSON.
func registerDependencyHandlers(d *storageDispatcher, store storage.Store) {
	// Task dependencies
	d.register("create", "task_dependencies", createTaskDependencyHandler(store))
	d.register("delete", "task_dependencies", deleteTaskDependencyHandler(store))
	d.register("list", "task_dependencies", listTaskDependenciesHandler(store))
	d.register("check_cycle", "task_dependencies", checkTaskDependencyCycleHandler(store))

	// Release dependencies
	d.register("create", "release_dependencies", createReleaseDependencyHandler(store))
	d.register("delete", "release_dependencies", deleteReleaseDependencyHandler(store))
	d.register("list", "release_dependencies", listReleaseDependenciesHandler(store))
	d.register("check_cycle", "release_dependencies", checkReleaseDependencyCycleHandler(store))
}

// --- Task dependency request types ---

type createTaskDependencyRequest struct {
	Entity string                     `json:"entity"`
	Body   model.CreateTaskDependency `json:"body"`
}

type deleteTaskDependencyRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

type listTaskDependenciesRequest struct {
	Entity string                       `json:"entity"`
	Filter storage.TaskDependencyFilter `json:"filter"`
}

type checkTaskCycleRequest struct {
	Entity          string `json:"entity"`
	TaskID          string `json:"task_id"`
	DependsOnTaskID string `json:"depends_on_task_id"`
}

// --- Release dependency request types ---

type createReleaseDependencyRequest struct {
	Entity string                        `json:"entity"`
	Body   model.CreateReleaseDependency `json:"body"`
}

type deleteReleaseDependencyRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

type listReleaseDependenciesRequest struct {
	Entity string                          `json:"entity"`
	Filter storage.ReleaseDependencyFilter `json:"filter"`
}

type checkReleaseCycleRequest struct {
	Entity             string `json:"entity"`
	ReleaseID          string `json:"release_id"`
	DependsOnReleaseID string `json:"depends_on_release_id"`
}

// --- Task dependency handlers ---

func createTaskDependencyHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req createTaskDependencyRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse create task_dependencies request: %v", err),
			}
		}

		dep, err := store.CreateTaskDependency(ctx, req.Body)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("create task dependency: %v", err),
			}
		}

		result, err := json.Marshal(dep)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("marshal task dependency: %v", err),
			}
		}
		return result, nil
	}
}

func deleteTaskDependencyHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req deleteTaskDependencyRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse delete task_dependencies request: %v", err),
			}
		}

		if err := store.DeleteTaskDependency(ctx, req.ID); err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("delete task dependency: %v", err),
			}
		}

		return json.RawMessage(`{}`), nil
	}
}

func listTaskDependenciesHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req listTaskDependenciesRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse list task_dependencies request: %v", err),
			}
		}

		deps, err := store.ListTaskDependencies(ctx, req.Filter)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("list task dependencies: %v", err),
			}
		}

		// Wrap in {"data": [...]} envelope for list responses.
		result, err := json.Marshal(map[string]any{"data": deps})
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("marshal task dependencies list: %v", err),
			}
		}
		return result, nil
	}
}

func checkTaskDependencyCycleHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req checkTaskCycleRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse check_cycle task_dependencies request: %v", err),
			}
		}

		hasCycle, err := store.HasTaskDependencyCycle(ctx, req.TaskID, req.DependsOnTaskID)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("check task dependency cycle: %v", err),
			}
		}

		result, err := json.Marshal(map[string]bool{"has_cycle": hasCycle})
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("marshal cycle check result: %v", err),
			}
		}
		return result, nil
	}
}

// --- Release dependency handlers ---

func createReleaseDependencyHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req createReleaseDependencyRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse create release_dependencies request: %v", err),
			}
		}

		dep, err := store.CreateReleaseDependency(ctx, req.Body)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("create release dependency: %v", err),
			}
		}

		result, err := json.Marshal(dep)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("marshal release dependency: %v", err),
			}
		}
		return result, nil
	}
}

func deleteReleaseDependencyHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req deleteReleaseDependencyRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse delete release_dependencies request: %v", err),
			}
		}

		if err := store.DeleteReleaseDependency(ctx, req.ID); err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("delete release dependency: %v", err),
			}
		}

		return json.RawMessage(`{}`), nil
	}
}

func listReleaseDependenciesHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req listReleaseDependenciesRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse list release_dependencies request: %v", err),
			}
		}

		deps, err := store.ListReleaseDependencies(ctx, req.Filter)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("list release dependencies: %v", err),
			}
		}

		// Wrap in {"data": [...]} envelope for list responses.
		result, err := json.Marshal(map[string]any{"data": deps})
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("marshal release dependencies list: %v", err),
			}
		}
		return result, nil
	}
}

func checkReleaseDependencyCycleHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req checkReleaseCycleRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse check_cycle release_dependencies request: %v", err),
			}
		}

		hasCycle, err := store.HasReleaseDependencyCycle(ctx, req.ReleaseID, req.DependsOnReleaseID)
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("check release dependency cycle: %v", err),
			}
		}

		result, err := json.Marshal(map[string]bool{"has_cycle": hasCycle})
		if err != nil {
			return nil, &ProtocolError{
				Code:    "INTERNAL",
				Message: fmt.Sprintf("marshal cycle check result: %v", err),
			}
		}
		return result, nil
	}
}
