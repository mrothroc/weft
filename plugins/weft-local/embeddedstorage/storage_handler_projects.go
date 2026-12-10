package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// projectRequest is the envelope for project/epic/journey storage requests.
// It mirrors the entityRequest sent by StorageAdapter.
type projectRequest struct {
	Entity string          `json:"entity"`
	ID     string          `json:"id,omitempty"`
	Filter json.RawMessage `json:"filter,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// mapStoreError converts a storage-layer error into a ProtocolError.
func mapStoreError(err error, entity string) error {
	if err == nil {
		return nil
	}
	var addition *taskpolicy.ReleaseAdditionError
	if errors.As(err, &addition) {
		code := ProtocolCodeInvalid
		if addition.Kind == taskpolicy.ReleaseAdditionUnavailable {
			code = "UNAVAILABLE"
		}
		details := map[string]any{"error_kind": addition.Kind}
		if addition.ReleaseID != "" {
			details["release_id"] = addition.ReleaseID
		}
		return &ProtocolError{Code: code, Message: addition.Error(), Details: details}
	}
	if errors.Is(err, model.ErrNotFound) {
		return &ProtocolError{Code: ProtocolCodeNotFound, Message: fmt.Sprintf("%s not found", entity)}
	}
	if errors.Is(err, model.ErrConflict) {
		return &ProtocolError{Code: ProtocolCodeConflict, Message: fmt.Sprintf("%s conflict: %v", entity, err)}
	}
	if errors.Is(err, model.ErrInvalid) {
		return &ProtocolError{Code: ProtocolCodeInvalid, Message: fmt.Sprintf("%s invalid: %v", entity, err)}
	}
	return &ProtocolError{Code: ProtocolCodeInternal, Message: fmt.Sprintf("%s error: %v", entity, err)}
}

// marshalEntity marshals v to JSON, returning a ProtocolError on failure.
func marshalEntity(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("marshal result: %v", err)}
	}
	return data, nil
}

// listEnvelope wraps a slice in {"data": [...]} for sendListAndDecode compatibility.
func listEnvelope(v any) (json.RawMessage, error) {
	inner, err := json.Marshal(v)
	if err != nil {
		return nil, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("marshal list: %v", err)}
	}
	return json.Marshal(map[string]json.RawMessage{"data": inner})
}

// registerProjectHandlers registers real handlers for Project, Epic, and
// Journey CRUD entities backed by the provided storage.Store.
func registerProjectHandlers(d *storageDispatcher, store storage.Store) {
	// --- Projects ---
	d.register("list", "projects", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var filter storage.ProjectFilter
		if err := decodeListFilter(params, &filter); err != nil {
			return nil, err
		}
		projects, err := store.ListProjects(ctx, filter)
		if err != nil {
			return nil, mapStoreError(err, "project")
		}
		return listEnvelope(projects)
	})

	d.register("get", "projects", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		project, err := store.GetProject(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "project")
		}
		return marshalEntity(project)
	})

	d.register("create", "projects", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		var body model.CreateProject
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse body: %v", err)}
		}
		project, err := store.CreateProject(ctx, body)
		if err != nil {
			return nil, mapStoreError(err, "project")
		}
		return marshalEntity(project)
	})

	d.register("update", "projects", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		var body model.UpdateProject
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse body: %v", err)}
		}
		project, err := store.UpdateProject(ctx, req.ID, body)
		if err != nil {
			return nil, mapStoreError(err, "project")
		}
		return marshalEntity(project)
	})

	d.register("delete", "projects", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if err := store.DeleteProject(ctx, req.ID); err != nil {
			return nil, mapStoreError(err, "project")
		}
		return json.RawMessage(`null`), nil
	})

	// --- Epics ---
	d.register("list", "epics", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var filter storage.EpicFilter
		if err := decodeListFilter(params, &filter); err != nil {
			return nil, err
		}
		resolved, ids, err := resolveStorageScope(ctx, store, params)
		if err != nil {
			return nil, err
		}
		filter.ProjectIDs = ids
		epics, err := store.ListEpics(ctx, filter)
		if err != nil {
			return nil, mapStoreError(err, "epic")
		}
		return scopedListEnvelope(epics, resolved, filter)
	})

	d.register("get", "epics", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		epic, err := store.GetEpic(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "epic")
		}
		return marshalEntity(epic)
	})

	d.register("create", "epics", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		var body model.CreateEpic
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse body: %v", err)}
		}
		epic, err := store.CreateEpic(ctx, body)
		if err != nil {
			return nil, mapStoreError(err, "epic")
		}
		return marshalEntity(epic)
	})

	d.register("update", "epics", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		var body model.UpdateEpic
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse body: %v", err)}
		}
		epic, err := store.UpdateEpic(ctx, req.ID, body)
		if err != nil {
			return nil, mapStoreError(err, "epic")
		}
		return marshalEntity(epic)
	})

	d.register("delete", "epics", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if err := store.DeleteEpic(ctx, req.ID); err != nil {
			return nil, mapStoreError(err, "epic")
		}
		return json.RawMessage(`null`), nil
	})

	// --- Journeys ---
	d.register("list", "journeys", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var filter storage.JourneyFilter
		if err := decodeListFilter(params, &filter); err != nil {
			return nil, err
		}
		resolved, ids, err := resolveStorageScope(ctx, store, params)
		if err != nil {
			return nil, err
		}
		filter.ProjectIDs = ids
		journeys, err := store.ListJourneys(ctx, filter)
		if err != nil {
			return nil, mapStoreError(err, "journey")
		}
		return scopedListEnvelope(journeys, resolved, filter)
	})

	d.register("get", "journeys", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		journey, err := store.GetJourney(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "journey")
		}
		return marshalEntity(journey)
	})

	d.register("create", "journeys", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		var body model.CreateJourney
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse body: %v", err)}
		}
		journey, err := store.CreateJourney(ctx, body)
		if err != nil {
			return nil, mapStoreError(err, "journey")
		}
		return marshalEntity(journey)
	})

	d.register("update", "journeys", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		var body model.UpdateJourney
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse body: %v", err)}
		}
		journey, err := store.UpdateJourney(ctx, req.ID, body)
		if err != nil {
			return nil, mapStoreError(err, "journey")
		}
		return marshalEntity(journey)
	})

	d.register("delete", "journeys", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req projectRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse request: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		if err := store.DeleteJourney(ctx, req.ID); err != nil {
			return nil, mapStoreError(err, "journey")
		}
		return json.RawMessage(`null`), nil
	})
}
