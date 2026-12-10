package plugins

import (
	"strings"
	"testing"
)

// TestFirstUseServedDocCarriesTrackerLayering pins the served first-use topic's
// framing: weft sits below a team tracker, one ticket becomes one weft release,
// and the work links back with a `ticket:<system>:<id>` label. The body is read
// through ReadBuiltinFile, the same embedded path the binary serves, so this
// guard fails if the served paragraph is dropped from the source topic.
func TestFirstUseServedDocCarriesTrackerLayering(t *testing.T) {
	data, err := ReadBuiltinFile("weft-local/docs/first-use.md")
	if err != nil {
		t.Fatalf("ReadBuiltinFile(weft-local/docs/first-use.md): %v", err)
	}
	if len(data) == 0 {
		t.Fatal("served first-use topic is empty")
	}
	flat := strings.Join(strings.Fields(strings.ToLower(string(data))), " ")
	for _, phrase := range []string{
		"weft sits below a team tracker",
		"one ticket becomes one weft release",
		"ticket:<system>:<id>",
		"ticket:github:owner/repo#123",
		"ticket:linear:abc-123",
		"weft releases list --label",
	} {
		if !strings.Contains(flat, phrase) {
			t.Errorf("served first-use topic is missing %q", phrase)
		}
	}
}

func TestFirstUseServedDocExplainsAcceptanceCommands(t *testing.T) {
	data, err := ReadBuiltinFile("weft-local/docs/first-use.md")
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(data)), " ")
	for _, phrase := range []string{
		"Recording an acceptance command in a weft-local task documents the check for the implementer to run",
		"declare the command as an argv list under `verification.commands` in `.weft/verification.yaml`",
		"Declare a repository verification command",
		"`AC not evaluated`",
	} {
		if !strings.Contains(flat, phrase) {
			t.Errorf("served first-use command guidance is missing %q", phrase)
		}
	}
}

// TestFirstUseServedDocCarriesFirstRunCommands pins the commands each early
// step of the served first-use topic must name: the per-project plugin opt-out
// and its confirmation, the ad hoc dispatch that owns the claim and completion,
// and the read that lists a run's gate evaluations.
func TestFirstUseServedDocCarriesFirstRunCommands(t *testing.T) {
	data, err := ReadBuiltinFile("weft-local/docs/first-use.md")
	if err != nil {
		t.Fatalf("ReadBuiltinFile(weft-local/docs/first-use.md): %v", err)
	}
	flat := strings.Join(strings.Fields(strings.ToLower(string(data))), " ")
	for _, phrase := range []string{
		`weft config set plugins_disabled '["<plugin>"]'`,
		"weft auth status",
		"weft tasks dispatch <task-id> --placement adhoc --executor <engine>",
		"weft tasks list_gate_evaluations --task-id <id>",
	} {
		if !strings.Contains(flat, phrase) {
			t.Errorf("served first-use topic is missing %q", phrase)
		}
	}
}
