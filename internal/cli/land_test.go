package cli

import (
	"bytes"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/landqueue"
)

func TestLandCLIFlaggedExitCode(t *testing.T) {
	report := landqueue.Report{QueueID: "fixture", Items: []landqueue.ItemResult{{
		Key: "first", State: "landed", Settlement: &landqueue.Settlement{Disposition: "flagged", Reason: "completion-refused"},
	}}}
	report.Finish(landqueue.Flagged, nil)
	var output bytes.Buffer
	err := emitLandReport(&output, report)
	var decoded landqueue.Report
	if parseErr := json.Unmarshal(output.Bytes(), &decoded); parseErr != nil {
		t.Fatal(parseErr)
	}
	if commandExitCode(err) != 5 || decoded.Exit != 5 || decoded.Outcome != landqueue.Flagged {
		t.Fatalf("flagged CLI result: exit %d, output %s", commandExitCode(err), output.String())
	}
}
