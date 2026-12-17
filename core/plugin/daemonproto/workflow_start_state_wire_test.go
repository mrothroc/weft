package daemonproto

import (
	"encoding/json"
	"testing"
)

// TestWorkflowStartStateParams_AbsentAndEmptyAreDifferent proves the wire can
// tell "the caller did not supply a status" apart from "the caller supplied an
// empty status". ADR 0015 fails closed on the former and treats the latter as
// a legitimate "no status names a state", so the two must not collapse to the
// same bytes.
func TestWorkflowStartStateParams_AbsentAndEmptyAreDifferent(t *testing.T) {
	// status ABSENT -> emitted as explicit JSON null (no omitempty).
	absent, err := json.Marshal(WorkflowStartStateParams{TaskID: "t1"})
	if err != nil {
		t.Fatalf("marshal absent status: %v", err)
	}
	var absentKeys map[string]json.RawMessage
	if err := json.Unmarshal(absent, &absentKeys); err != nil {
		t.Fatalf("unmarshal absent params: %v", err)
	}
	if _, ok := absentKeys["adhoc_entry_version"]; ok {
		t.Fatal("legacy request opted into entry checks")
	}
	if got := string(absentKeys["status"]); got != "null" {
		t.Fatalf("absent status encodes as %s, want null (so absence is observable on the wire)", got)
	}

	// status PRESENT but empty -> `"status":""`, a distinct payload.
	empty := ""
	present, err := json.Marshal(WorkflowStartStateParams{TaskID: "t1", Status: &empty})
	if err != nil {
		t.Fatalf("marshal empty status: %v", err)
	}
	var presentKeys map[string]json.RawMessage
	if err := json.Unmarshal(present, &presentKeys); err != nil {
		t.Fatalf("unmarshal empty params: %v", err)
	}
	if got := string(presentKeys["status"]); got != `""` {
		t.Fatalf("empty status encodes as %s, want \"\"", got)
	}

	// recorded_state is OPTIONAL: absent is omitted, empty is present-empty.
	var noRecorded map[string]json.RawMessage
	if err := json.Unmarshal(absent, &noRecorded); err != nil {
		t.Fatalf("unmarshal absent params: %v", err)
	}
	if _, ok := noRecorded["recorded_state"]; ok {
		t.Fatalf("absent recorded_state must be omitted, got %s", noRecorded["recorded_state"])
	}
	state := ""
	withRecorded, err := json.Marshal(WorkflowStartStateParams{TaskID: "t1", Status: &empty, RecordedState: &state})
	if err != nil {
		t.Fatalf("marshal recorded_state: %v", err)
	}
	var recordedKeys map[string]json.RawMessage
	if err := json.Unmarshal(withRecorded, &recordedKeys); err != nil {
		t.Fatalf("unmarshal recorded params: %v", err)
	}
	if got := string(recordedKeys["recorded_state"]); got != `""` {
		t.Fatalf("empty recorded_state encodes as %s, want \"\"", got)
	}
}

// TestWorkflowStartStateResult_NeitherFieldIsOmitted proves a malformed success
// (empty start_state, empty source) is still visible as a SUCCESS on the wire
// rather than collapsing into an absent-field payload. The host refuses such a
// response; if the fields were omitempty the refusal would have to guess.
func TestWorkflowStartStateResult_NeitherFieldIsOmitted(t *testing.T) {
	b, err := json.Marshal(WorkflowStartStateResult{})
	if err != nil {
		t.Fatalf("marshal zero result: %v", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatalf("unmarshal zero result: %v", err)
	}
	if _, ok := keys["adhoc_entry_version"]; ok {
		t.Fatal("legacy reply advertised an entry check")
	}
	for _, want := range []string{"start_state", "source"} {
		if _, ok := keys[want]; !ok {
			t.Fatalf("zero WorkflowStartStateResult omits %q; both fields must always be encoded (got %s)", want, b)
		}
	}
}

// TestWorkflowStartStateSourceVocabulary pins the closed `source` vocabulary.
// The host logs source and does not branch on it, but a value outside this set
// means the plugin answered a question the host did not ask.
func TestWorkflowStartStateSourceVocabulary(t *testing.T) {
	pins := map[string]string{
		WorkflowStartSourceStatusMatch:    "status_match",
		WorkflowStartSourceRecordedState:  "recorded_state",
		WorkflowStartSourceInitial:        "initial",
		WorkflowStartSourceProviderResume: "provider_resume",
	}
	for got, want := range pins {
		if got != want {
			t.Errorf("workflow start-state source drifted: got %q want %q", got, want)
		}
	}
	if len(pins) != 4 {
		t.Fatalf("expected 4 source values, got %d", len(pins))
	}
}

// TestWorkflowStartStateErrorKindsAreDistinguishable pins the three outcomes
// that must never look alike: the plugin declined a mapping it owns, the plugin
// has not implemented the mapping yet, and the plugin has no such method.
func TestWorkflowStartStateErrorKindsAreDistinguishable(t *testing.T) {
	kinds := map[string]string{
		CodeWorkflowStartDeclined:            "WORKFLOW_START_DECLINED",
		CodeWorkflowStartNotImplemented:      "WORKFLOW_START_NOT_IMPLEMENTED",
		ErrorKindWorkflowStartDeclined:       "workflow_start_declined",
		ErrorKindWorkflowStartNotImplemented: "workflow_start_not_implemented",
		ErrorKindMethodNotFound:              "method_not_found",
		CodeWorkflowStartUnavailable:         "WORKFLOW_START_UNAVAILABLE",
		CodeWorkflowStartTaskNotFound:        "NOT_FOUND",
		ErrorKindWorkflowStartUnavailable:    "workflow_start_unavailable",
		ErrorKindWorkflowStartTaskNotFound:   "workflow_start_task_not_found",
	}
	for got, want := range kinds {
		if got != want {
			t.Errorf("error vocabulary drifted: got %q want %q", got, want)
		}
	}
}

func TestErrorWithKind(t *testing.T) {
	pe := ErrorWithKind(CodeWorkflowStartNotImplemented, "not yet", ErrorKindWorkflowStartNotImplemented)
	if pe.Code != "WORKFLOW_START_NOT_IMPLEMENTED" {
		t.Fatalf("code = %q", pe.Code)
	}
	if pe.Details["error_kind"] != "workflow_start_not_implemented" {
		t.Fatalf("error_kind = %v", pe.Details["error_kind"])
	}
	if pe.Error() != "WORKFLOW_START_NOT_IMPLEMENTED: not yet" {
		t.Fatalf("Error() = %q", pe.Error())
	}
}
