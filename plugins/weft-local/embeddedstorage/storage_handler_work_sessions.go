package embeddedstorage

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// registerWorkSessionHandlers wires the work_sessions storage
// surface into the embedded dispatcher.
// The handlers keep lifecycle reads and writes available over the storage
// protocol without exposing the retired after-the-fact attachment surface.
//
// Method ↔ wire-method table (must match
// internal/storage/pluginadapter/storage_adapter_work_sessions.go):
//
//	BeginWorkSession             → method="begin"             body=BeginWorkSession
//	EndWorkSession               → method="end"               id=session_id body=EndWorkSession
//	GetWorkSession               → method="get"               id=session_id
//	ListWorkSessions             → method="list"              filter=WorkSessionFilter
func registerWorkSessionHandlers(d *storageDispatcher, store storage.Store) {
	d.register("begin", "work_sessions", beginWorkSessionHandler(store))
	d.register("end", "work_sessions", endWorkSessionHandler(store))
	d.register("get", "work_sessions", getWorkSessionHandler(store))
	d.register("list", "work_sessions", listWorkSessionsHandler(store))
}

// workSessionBeginRequest is the envelope for BeginWorkSession.
type workSessionBeginRequest struct {
	Entity string                 `json:"entity"`
	Body   model.BeginWorkSession `json:"body"`
}

// workSessionEndRequest is the envelope for EndWorkSession.
type workSessionEndRequest struct {
	Entity string               `json:"entity"`
	ID     string               `json:"id"`
	Body   model.EndWorkSession `json:"body"`
}

// workSessionGetRequest is the envelope for GetWorkSession.
type workSessionGetRequest struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

// workSessionListRequest is the envelope for ListWorkSessions.
type workSessionListRequest struct {
	Entity string                    `json:"entity"`
	Filter storage.WorkSessionFilter `json:"filter"`
}

func beginWorkSessionHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req workSessionBeginRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid begin work_sessions params: %v", err)}
		}
		result, err := store.BeginWorkSession(ctx, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "work session")
		}
		return json.Marshal(result)
	}
}

func endWorkSessionHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req workSessionEndRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid end work_sessions params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		result, err := store.EndWorkSession(ctx, req.ID, req.Body)
		if err != nil {
			return nil, mapStoreError(err, "work session")
		}
		return json.Marshal(result)
	}
}

func getWorkSessionHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req workSessionGetRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid get work_sessions params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}
		result, err := store.GetWorkSession(ctx, req.ID)
		if err != nil {
			return nil, mapStoreError(err, "work session")
		}
		return json.Marshal(result)
	}
}

func listWorkSessionsHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req workSessionListRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid list work_sessions params: %v", err)}
		}
		results, err := store.ListWorkSessions(ctx, req.Filter)
		if err != nil {
			return nil, mapStoreError(err, "work session")
		}
		// Empty slice is a valid "no matches" response — JSON-encode as []
		// rather than null so the caller's `[]model.WorkSession` decode
		// sees an empty slice.
		if results == nil {
			results = []model.WorkSession{}
		}
		return json.Marshal(results)
	}
}
