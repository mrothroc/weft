package runcomposition_test

import (
	"encoding/json"
	"os/exec"
	"testing"
)

func confineJournalReader(t *testing.T, roots, args []string) ([]string, bool) {
	const sandbox = "/usr/bin/sandbox-exec"
	// Probe separately so a malformed generated policy fails the test.
	if exec.CommandContext(t.Context(), sandbox, "-p", "(version 1)(allow default)", "/usr/bin/true").Run() != nil {
		return nil, false
	}
	profile := "(version 1)(allow default)(deny file-write*)(allow file-write* (literal \"/dev/null\"))"
	for _, path := range roots {
		quoted, err := json.Marshal(path)
		if err != nil {
			t.Fatal(err)
		}
		profile += "(allow file-write* (subpath " + string(quoted) + "))"
	}
	return append([]string{sandbox, "-p", profile}, args...), true
}
