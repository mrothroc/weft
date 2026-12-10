package sqlite_test

import (
	"encoding/json"
	"testing"
)

func mutationJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
