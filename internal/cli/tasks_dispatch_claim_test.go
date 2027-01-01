package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestAdhocDispatchRefusesHalfDesignClearance(t *testing.T) {
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) {
		t.Fatal("booted dispatch before validating clearance")
		return nil, nil
	}
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
	for _, args := range [][]string{
		{"task", "--placement", "adhoc", "--design-cleared-by", "X"},
		{"task", "--placement", "adhoc", "--design-cleared-reason", "Y"},
		{"task", "--placement", "adhoc", "--design-cleared-by=X", "--design-cleared-reason= "},
		{"task", "--placement", "adhoc", "--design-cleared-by=", "--design-cleared-reason="},
		{"task", "--design-cleared-by=X", "--design-cleared-reason=Y"},
		{"task", "--placement", "other", "--design-cleared-by=X", "--design-cleared-reason=Y"},
		{"--placement", "adhoc", "--prompt", "test", "--design-cleared-by=X", "--design-cleared-reason=Y"},
	} {
		cmd := newTasksDispatchCommand()
		cmd.SetArgs(args)
		cmd.SetOut(new(bytes.Buffer))
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "--design-cleared-by") || !strings.Contains(err.Error(), "--design-cleared-reason") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestAdhocDispatchReportsAuthorshipOutcome(t *testing.T) {
	for _, name := range []string{"MISMATCH", "WAIVED", "MATCH", "UNDETERMINED", "NOT_APPLICABLE"} {
		a := daemonproto.ClaimAssessment{Outcome: name, Reason: "quoted \"text\"\nline"}
		out := dispatch.DispatchOutcome{Placement: "adhoc", ClaimReport: dispatch.ClaimReport{Authorship: &a}}
		failure := errors.New("activation failed after claim")
		var buf bytes.Buffer
		if err := renderDispatchAs("text", &buf, out, failure); err == nil || !strings.Contains(buf.String(), "authorship.outcome="+name+` authorship.reason="quoted \"text\"\nline"`) {
			t.Fatalf("text: %s", buf.String())
		}
		buf.Reset()
		var got struct {
			Authorship daemonproto.ClaimAssessment
			Outcome    string
		}
		if err := renderDispatchAs("json", &buf, out, failure); err == nil || json.Unmarshal(buf.Bytes(), &got) != nil || got.Authorship != a || got.Outcome != "refused" {
			t.Fatalf("json: %s", buf.String())
		}
	}
}
