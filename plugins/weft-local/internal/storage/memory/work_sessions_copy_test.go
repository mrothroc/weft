package memory

import (
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestMemoryWorkSessionMetadataOwnership(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(map[bool]string{false: "populated", true: "empty"}[empty], func(t *testing.T) {
			s := NewWorkSessionStore()
			input := map[string]string{}
			if !empty {
				input["original"] = "kept"
			}
			created, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{AgentID: "agent", TaskID: "task", RepoRoot: "/root", ExecutionSource: "local", Metadata: input})
			if err != nil {
				t.Fatal(err)
			}
			input["input"] = "mutated"
			if created.Metadata == nil {
				t.Fatal("non-nil empty metadata lost")
			}
			created.Metadata["returned"] = "mutated"
			assertStored := func() {
				t.Helper()
				got, err := s.GetWorkSession(t.Context(), created.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Metadata) != map[bool]int{false: 1, true: 0}[empty] {
					t.Fatalf("caller metadata mutated store: %v", got.Metadata)
				}
				if !empty && got.Metadata["original"] != "kept" {
					t.Fatal("original metadata changed")
				}
			}
			assertStored()
			got, err := s.GetWorkSession(t.Context(), created.ID)
			if err != nil {
				t.Fatal(err)
			}
			got.Metadata["get"] = "mutated"
			assertStored()
			listed, err := s.ListWorkSessions(t.Context(), storage.WorkSessionFilter{})
			if err != nil || len(listed) != 1 {
				t.Fatalf("list %v %v", listed, err)
			}
			listed[0].Metadata["list"] = "mutated"
			assertStored()
			terminalInput := map[string]string{"terminal": "kept"}
			ended, err := s.EndWorkSession(t.Context(), created.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded, Metadata: terminalInput})
			if err != nil {
				t.Fatal(err)
			}
			terminalInput["terminal"] = "changed"
			ended.Metadata["terminal"] = "changed"
			final, err := s.GetWorkSession(t.Context(), created.ID)
			if err != nil || final.Metadata["terminal"] != "kept" {
				t.Fatalf("terminal metadata alias: %+v %v", final, err)
			}
		})
	}
	original := model.WorkSession{Metadata: map[string]string{}}
	cloned := cloneWorkSession(original)
	cloned.Metadata["new"] = "value"
	if len(original.Metadata) != 0 {
		t.Fatal("empty cloned metadata aliases original")
	}
}
