package model

import (
	"encoding/json"
	"testing"
)

func TestEndWorkSessionPascalCaseWireKeys(t *testing.T) {
	raw, err := json.Marshal(EndWorkSession{Status: WorkSessionStatusRevoked, Metadata: map[string]string{"reason": "expired"}})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["Status"] == nil || fields["status"] != nil {
		t.Fatalf("closure status lacks PascalCase wire key: %s", raw)
	}
	if fields["Metadata"] == nil || fields["metadata"] != nil {
		t.Fatalf("closure metadata lacks PascalCase wire key: %s", raw)
	}
	var legacy EndWorkSession
	if err := json.Unmarshal([]byte(`{"Status":"revoked","Metadata":{"reason":"expired"}}`), &legacy); err != nil || legacy.Metadata["reason"] != "expired" || legacy.Status != WorkSessionStatusRevoked {
		t.Fatal("legacy metadata decode broke")
	}
}
