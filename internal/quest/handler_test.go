package quest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/apperrors"
)

func newTestHandler(t *testing.T) (*Handler, *Store) {
	t.Helper()
	s := newTestStore(t)
	return NewHandler(NewService(s)), s
}

func handle(t *testing.T, h *Handler, args map[string]any) json.RawMessage {
	t.Helper()
	raw, _ := json.Marshal(args)
	res, err := h.Handle(context.Background(), raw)
	if err != nil {
		t.Fatalf("Handle(%v): %v", args, err)
	}
	return res
}

func TestHandler_New_ResultShapeForMirror(t *testing.T) {
	h, _ := newTestHandler(t)
	res := handle(t, h, map[string]any{"action": "new", "title": "focus"})
	// The mirror unmarshals new/side results into {id, name, summary}.
	var q struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(res, &q); err != nil {
		t.Fatalf("unmarshal new result: %v", err)
	}
	if q.ID == "" || q.Name != "focus" {
		t.Fatalf("unexpected new result: %+v (%s)", q, res)
	}
}

func TestHandler_Done_ResultShapeForMirror(t *testing.T) {
	h, _ := newTestHandler(t)
	handle(t, h, map[string]any{"action": "new", "title": "x"})
	res := handle(t, h, map[string]any{"action": "done", "summary": "wrapped"})
	var dr struct {
		Archived *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"archived"`
		Resumed json.RawMessage `json:"resumed"`
	}
	if err := json.Unmarshal(res, &dr); err != nil {
		t.Fatalf("unmarshal done result: %v", err)
	}
	if dr.Archived == nil || dr.Archived.ID == "" || dr.Archived.Name != "x" {
		t.Fatalf("unexpected done result: %s", res)
	}
}

func TestHandler_Switch_ResultShapeForMirror(t *testing.T) {
	h, _ := newTestHandler(t)
	handle(t, h, map[string]any{"action": "new", "title": "alpha task"})
	handle(t, h, map[string]any{"action": "lobby"})
	handle(t, h, map[string]any{"action": "new", "title": "beta"})
	res := handle(t, h, map[string]any{"action": "switch", "query": "alpha"})
	var sr struct {
		Matched *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"matched"`
		Alternatives json.RawMessage `json:"alternatives"`
	}
	if err := json.Unmarshal(res, &sr); err != nil {
		t.Fatalf("unmarshal switch result: %v", err)
	}
	if sr.Matched == nil || sr.Matched.Name != "alpha task" {
		t.Fatalf("unexpected switch result: %s", res)
	}
}

func TestHandler_Status_And_Lobby(t *testing.T) {
	h, _ := newTestHandler(t)
	res := handle(t, h, map[string]any{"action": "status"})
	var st struct {
		InLobby bool `json:"in_lobby"`
	}
	if err := json.Unmarshal(res, &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if !st.InLobby {
		t.Fatal("expected in_lobby on fresh store")
	}

	handle(t, h, map[string]any{"action": "new", "title": "q"})
	res = handle(t, h, map[string]any{"action": "lobby"})
	var lob struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(res, &lob); err != nil {
		t.Fatalf("unmarshal lobby: %v", err)
	}
	if lob.Status != "in_lobby" {
		t.Fatalf("expected in_lobby, got %q", lob.Status)
	}
}

func TestHandler_MissingRequiredField(t *testing.T) {
	h, _ := newTestHandler(t)
	for _, action := range []string{"new", "side"} {
		raw, _ := json.Marshal(map[string]any{"action": action})
		_, err := h.Handle(context.Background(), raw)
		if !errors.Is(err, apperrors.ErrInvalid) {
			t.Fatalf("%s without title: expected ErrInvalid, got %v", action, err)
		}
	}
	raw, _ := json.Marshal(map[string]any{"action": "switch"})
	if _, err := h.Handle(context.Background(), raw); !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("switch without query: expected ErrInvalid, got %v", err)
	}
}

func TestHandler_UnknownAndEmptyAction(t *testing.T) {
	h, _ := newTestHandler(t)
	raw, _ := json.Marshal(map[string]any{"action": "bogus"})
	if _, err := h.Handle(context.Background(), raw); !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("expected ErrInvalid for unknown action, got %v", err)
	}
	raw, _ = json.Marshal(map[string]any{})
	if _, err := h.Handle(context.Background(), raw); !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty action, got %v", err)
	}
}

func TestHandler_Journal_DataEnvelope(t *testing.T) {
	h, _ := newTestHandler(t)
	res := handle(t, h, map[string]any{"action": "new", "title": "q"})
	var q struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(res, &q)
	res = handle(t, h, map[string]any{"action": "journal", "quest_id": q.ID})
	var jr struct {
		Data []QuestJournalEntry `json:"data"`
	}
	if err := json.Unmarshal(res, &jr); err != nil {
		t.Fatalf("unmarshal journal: %v", err)
	}
	if len(jr.Data) != 1 || jr.Data[0].EventType != JournalEventQuestNew {
		t.Fatalf("expected 1 quest_new entry, got %+v", jr.Data)
	}
}
