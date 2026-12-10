//go:build unix

package runcomposition_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Red-on-base witness: the real gate rewind and native adapter must deliver
// findings to the child, not merely to the ignored TaskSpec.revision field.
func TestGateRevisionReachesNativePrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	wf := executionTwoStates + "gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: code_review, auto: true}\ngates: {code_review: {}}\n"
	f := nativeComposition(t, wf)
	f.gates.rejectFirst = true
	out, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(f.capture, "codex-1.stdin"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(filepath.Join(f.capture, "codex-2.stdin"))
	if err != nil {
		t.Fatal(err)
	}
	// Unknown hydration keys happened to leak findings through Extra on the
	// baseline native path. Require the shared, safely framed channel too.
	// The worker adapter receives a JSON quest, including rendered sections.
	var wire struct {
		RenderedSections []string `json:"rendered_sections"`
	}
	if err := json.Unmarshal(second, &wire); err != nil {
		t.Fatalf("invalid worker stdin: %v", err)
	}
	rendered := strings.Join(wire.RenderedSections, "\n")
	start := strings.Index(rendered, "BEGIN REVIEW DATA\n")
	end := strings.Index(rendered, "\nEND REVIEW DATA")
	if start < 0 || end <= start {
		t.Fatalf("visit-2 native input lacks framed review data: %s", second)
	}
	feedback := rendered[start:end]
	for _, want := range []string{"NEEDS_REVISION", "correctness", "error", "code_review"} {
		if !strings.Contains(feedback, want) {
			t.Errorf("visit-2 native stdin dropped %q: %s", want, second)
		}
	}
	if string(first) == string(second) {
		t.Error("gate rewind sent byte-identical native stdin")
	}
	if f.gates.calls != 2 || len(f.record(t, out.RunID).StageVisits) != 3 {
		t.Fatal("gate rewind was not exercised")
	}
	argv := strings.Join(f.argv(t, "codex", 2), " ")
	if !strings.Contains(argv, "resume author-session") {
		t.Fatalf("lost author affinity: %s", argv)
	}
}
