package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestPluginOptionsWiresEscalationStore(t *testing.T) {
	root := t.TempDir()
	// The explicitly selected SDLC file must not select the escalation root.
	p, err := weftlocal.New(filepath.Join(t.TempDir(), "sdlc.db"), pluginOptions(root, nil, false, false)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	path := filepath.Join(root, ".weft", "daemon.db")
	absent := func() {
		t.Helper()
		for _, name := range []string{filepath.Dir(path), path, path + "-wal", path + "-shm"} {
			if _, err := os.Stat(name); !os.IsNotExist(err) {
				t.Fatalf("unexpected artifact %s: %v", name, err)
			}
		}
	}
	absent()
	read := func() []escalation.Escalation {
		t.Helper()
		raw, err := p.HandleRequest(t.Context(), "tasks", json.RawMessage(`{"action":"list_escalations"}`))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Data []escalation.Escalation `json:"data"`
		}
		if err = json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Data == nil {
			t.Fatalf("null list: %s", raw)
		}
		return got.Data
	}
	if len(read()) != 0 {
		t.Fatal("cold list nonempty")
	}
	absent()
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	writer, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	esc, err := writer.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "task", Question: "Continue?"})
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	// Sibling subtests discriminate list and resolve independently on the old code.
	t.Run("same-session-list", func(t *testing.T) {
		rows := read()
		if len(rows) != 1 || rows[0].ID != esc.ID {
			t.Fatalf("writer record not visible: %+v", rows)
		}
	})
	t.Run("resolve", func(t *testing.T) {
		args, _ := json.Marshal(map[string]any{"action": "resolve_escalation", "escalation_id": esc.ID, "answer": "Proceed after manual inspection"})
		raw, err := p.HandleRequest(t.Context(), "tasks", args)
		if err != nil {
			t.Fatal(err)
		}
		var got escalation.Escalation
		if err = json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.ID != esc.ID || got.ResolvedAt == nil || got.ResolvedBy != "operator" {
			t.Fatalf("resolution: %s", raw)
		}
		if len(read()) != 0 {
			t.Fatal("resolved row still pending")
		}
	})
}
