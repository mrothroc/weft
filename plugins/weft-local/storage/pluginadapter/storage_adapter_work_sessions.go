package pluginadapter

import (
	"context"

	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// WorkSessionStore wire-protocol surface, introduced in an earlier change.
//
// Lives in its own file (not in storage_adapter.go) to keep the parent file
// under the project's 1000-line file cap. The cloud plugin (separate repo)
// implements the handler side; the wire contract is fixed here so the
// cloud-side PR is fill-in-the-blanks. All methods route through
// entity="work_sessions" with named methods that describe the lifecycle
// action (begin/end) rather than reusing
// generic create/update which would not capture the semantics cleanly.
//
// Method ↔ wire-method table:
//
//	BeginWorkSession             → method="begin"             body=BeginWorkSession
//	EndWorkSession               → method="end"               id=session_id body=EndWorkSession
//	GetWorkSession               → method="get"               id=session_id
//	ListWorkSessions             → method="list"              filter=WorkSessionFilter

func (s *StorageAdapter) BeginWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, error) {
	var result model.WorkSession
	err := s.sendAndDecode(ctx, "begin", entityRequest{Entity: "work_sessions", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) EndWorkSession(ctx context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	var result model.WorkSession
	err := s.sendAndDecode(ctx, "end", entityRequest{Entity: "work_sessions", ID: id, Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) GetWorkSession(ctx context.Context, id string) (*model.WorkSession, error) {
	var result model.WorkSession
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "work_sessions", ID: id}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) ListWorkSessions(ctx context.Context, f storage.WorkSessionFilter) ([]model.WorkSession, error) {
	var result []model.WorkSession
	err := s.sendListAndDecode(ctx, "list", entityRequest{Entity: "work_sessions", Filter: f}, &result)
	return result, err
}
