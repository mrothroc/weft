package sqlite

import (
	"encoding/json"
	"testing"
)

func TestDispatchSessionProjectionKeepsOpenHydratedContext(t *testing.T) {
	for _, input := range []string{
		`{"task":{"id":"task"},"process":{},"context":{"knowledge":null,"extra":{"work_session_id":"session","root":"/project"}},"verification":null}`,
		`{"task_spec":{"task":{"id":"task"},"context":{"knowledge":[],"extra":{"work_session_id":"session","other":42}}},"required_engine":"engine","contract":{}}`,
	} {
		id, err := dispatchQueuedSessionID(json.RawMessage(input))
		if err != nil || id != "session" {
			t.Fatalf("ordinary hydrated context refused: id=%q err=%v", id, err)
		}
	}
	for _, input := range []string{
		`{"context":{"extra":{"work_session_id":"wrong","work_session_id":"session"}}}`,
		`{"context":{"extra":{"WORK_SESSION_ID":"session"}}}`,
		`{"context":{"EXTRA":{"work_session_id":"session"}}}`,
		`{"CONTEXT":{"extra":{"work_session_id":"session"}}}`,
	} {
		if _, err := dispatchQueuedSessionID(json.RawMessage(input)); err == nil {
			t.Fatal("ambiguous session authority admitted")
		}
	}
}
