package jsonstrict

import (
	"encoding/json"
	"testing"
)

func TestOpenObjectExactMarkers(t *testing.T) {
	for _, raw := range []string{`{"Kind":"x"}`, `{"kind":"x","Kind":"y"}`, `null`, `[]`} {
		if _, err := Object([]byte(raw), []string{"kind"}); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if fields, err := Object([]byte(`{"kind":"x","extension":{}}`), []string{"kind"}); err != nil || len(fields) != 2 {
		t.Fatalf("valid open object: %v", err)
	}
}
func TestProjectOpenObject(t *testing.T) {
	var p struct {
		Kind string `json:"kind"`
	}
	if err := Project([]byte(`{"kind":"x","extension":1}`), &p); err != nil || p.Kind != "x" {
		t.Fatalf("open projection: %v", err)
	}
	if err := Project([]byte(`{"Kind":"x"}`), &p); err == nil {
		t.Fatal("alias accepted")
	}
}

type distinctTags struct {
	Lower bool `json:"allowed"`
	Upper bool `json:"ALLOWED"`
}

func TestDistinctFoldedTags(t *testing.T) {
	for _, raw := range []string{`{"allowed":true}`, `{"ALLOWED":true}`} {
		var p distinctTags
		if err := Decode([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		if err := Project([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
	}
	var p distinctTags
	if err := Decode([]byte(`{"allowed":true,"ALLOWED":false}`), &p); err == nil {
		t.Fatal("same-object fold collision accepted")
	}
}

func TestProjectPreservesRawMessage(t *testing.T) {
	var p struct {
		Raw json.RawMessage `json:"raw"`
	}
	raw := []byte(`{"extension":true,"raw":{ "x" : [ 1, 2 ] }}`)
	if err := Project(raw, &p); err != nil {
		t.Fatal(err)
	}
	if string(p.Raw) != `{ "x" : [ 1, 2 ] }` {
		t.Fatalf("opaque bytes changed: %s", p.Raw)
	}
}
