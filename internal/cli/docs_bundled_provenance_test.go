package cli

import (
	"os"
	"os/exec"
	"testing"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp/docs"
)

func TestBundledReferenceIndependentOfDiscovery(t *testing.T) {
	if os.Getenv("WEFT_DOC_REFERENCE_CHILD") != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=^TestBundledReferenceIndependentOfDiscovery$", "-test.v")
		cmd.Env = append(os.Environ(), "WEFT_DOC_REFERENCE_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	// A same-name project registration must not replace the immutable reference.
	docs.RegisterPluginTopicWithSource("weft-local", "release-planning", "", "shadow", "", nil, docs.SourceInfo{Tier: "project", Rank: 4})
	comparison, ref, reason := app.CompareBundledDoc("release-planning", "shadow")
	if comparison != "different" || ref == nil || reason != "" {
		t.Fatalf("%s %+v %s", comparison, ref, reason)
	}
	if ref.Owner != "weft-local" || ref.SourceSHA256 == docs.Digest("shadow") {
		t.Fatalf("%+v", ref)
	}
}
