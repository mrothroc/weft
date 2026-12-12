package sdlccontract

import (
	"strings"
	"testing"
)

func TestStockIndependentAttestationContract(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := string(MustRead("software-engineering"))
	for _, part := range []string{"execution: {session_affinity: needs_design}", "execution: {independent_of: needs_design, max_revision_rounds: 5}", "execution:artifact-finding-identity-v1", "execution.requires_capability: review:design-attestation-v1", "name: implement_design", "name: design_resume\n    status_projection: ready_for_implementation", "name: design_claimed\n    status_projection: claimed", "name: implement_design\n    status_projection: in_progress", ".weft/artifacts/design-verdict.json"} {
		if !strings.Contains(raw, part) {
			t.Errorf("missing independent stage contract: %s", part)
		}
	}
	if strings.Contains(raw, "weft designs") {
		t.Fatal("engine-run design command")
	}
}
