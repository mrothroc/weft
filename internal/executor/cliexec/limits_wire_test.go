package cliexec_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// TestQuestWithFeedbackDataCarriesLimits proves the JSON-wire path reaches the
// engine as a rendered section, because Quest.Limits is json:"-".
func TestQuestWithFeedbackDataCarriesLimits(t *testing.T) {
	deadline := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	quest := &iexecutor.Quest{
		Task:     iexecutor.TaskIdentity{ID: "fixture", Description: "original task"},
		Revision: &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect"},
		Limits:   iexecutor.RunLimits{Deadline: deadline, RevisionUsed: 1, RevisionLimit: 3},
	}
	wire, err := json.Marshal(cliexec.QuestWithFeedbackData(quest))
	if err != nil {
		t.Fatal(err)
	}
	got := string(wire)
	for _, want := range []string{
		"This attempt's deadline: 2000-01-01T00:00:00Z",
		"Revision rounds: 1 used, 2 remaining",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("wire quest dropped %q: %s", want, got)
		}
	}
	if strings.Contains(got, `"limits"`) {
		t.Fatalf("Limits field serialized onto the wire: %s", got)
	}
}

// TestQuestWithFeedbackDataLimitsByteParity keeps a quest with no feedback and
// no limits identical to its plain JSON encoding.
func TestQuestWithFeedbackDataLimitsByteParity(t *testing.T) {
	quest := &iexecutor.Quest{Task: iexecutor.TaskIdentity{ID: "fixture", Description: "task"}}
	plain, err := json.Marshal(quest)
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := json.Marshal(cliexec.QuestWithFeedbackData(quest))
	if err != nil {
		t.Fatal(err)
	}
	if string(wrapped) != string(plain) {
		t.Fatalf("no-limits wire changed\nplain:   %s\nwrapped: %s", plain, wrapped)
	}
}
