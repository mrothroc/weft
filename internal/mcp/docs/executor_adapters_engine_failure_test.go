package docs

import (
	"os"
	"strings"
	"testing"
)

// TestExecutorAdaptersNamesOnlyDiagnosticlessRunEndings pins the corrected
// guidance on retained engine failures. Classified provider failures are NOT
// diagnostic-less: pi's credential refusal (internal/executor/pi/credential_refusal_test.go)
// and claude's classified stream failure
// (internal/executor/claude/engine_failure_test.go) each produce a FailedEvent
// whose Err is an *executor.EngineExitError, so the served doc must not list
// them among the runs with nothing retained. It must still name the run endings
// that do retain none.
func TestExecutorAdaptersNamesOnlyDiagnosticlessRunEndings(t *testing.T) {
	raw, err := os.ReadFile("executor-adapters.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	const want = "Runs that end before the engine exits nonzero — a start failure, a timeout or a cancellation — retain no engine-exit diagnostic; so do gate refusals and workspace failures."
	if !strings.Contains(text, want) {
		t.Errorf("executor-adapters.md must name the run endings that retain no engine-exit diagnostic:\nwant %q", want)
	}
	if strings.Contains(text, "adapter-classified provider refusal") {
		t.Error("executor-adapters.md must not claim classified provider refusals retain no engine-exit diagnostic; pi and claude retain one")
	}
}
