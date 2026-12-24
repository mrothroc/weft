package stdio

import (
	"errors"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

func TestStdioEnvironmentProblemWireDecode(t *testing.T) {
	line := []byte(`{"action":"failed","task_id":"t1","reason":"ENVIRONMENT_PROBLEM/v1 credential sk-1234567890abcdefghijkl","attempt_count":1}`)
	event, err := parseAndValidate(line, "t1")
	if err != nil {
		t.Fatal(err)
	}
	failed, ok := event.(executor.FailedEvent)
	if !ok {
		t.Fatalf("event = %#v", event)
	}
	var problem *coreexecutor.EnvironmentProblemError
	if !errors.As(failed.Err, &problem) || problem.Problem.Kind != "credential" {
		t.Fatalf("err = %v", failed.Err)
	}
	if failed.Reason != problem.Problem.FailureReason() || !strings.Contains(failed.Reason, "[REDACTED]") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	malformed, err := parseAndValidate([]byte(`{"action":"failed","task_id":"t1","reason":"ENVIRONMENT_PROBLEM/v1 bogus secret","attempt_count":1}`), "t1")
	if err != nil {
		t.Fatal(err)
	}
	mf, ok := malformed.(executor.FailedEvent)
	if !ok || mf.Err != nil || mf.Reason != "invalid environment report" {
		t.Fatalf("malformed = %#v", malformed)
	}
}
