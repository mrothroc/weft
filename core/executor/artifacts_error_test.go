package executor

import (
	"errors"
	"testing"
)

func TestArtifactErrorNilCauseText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	if got := ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil).Error(); got != "ARTIFACT_HOOK_UNAVAILABLE" {
		t.Fatalf("nil-cause diagnostic = %q", got)
	}
	cause := errors.New("contract refused")
	err := ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", cause)
	var typed *ArtifactError
	if !errors.Is(err, cause) || !errors.As(err, &typed) || typed.ReasonCode() != "ARTIFACT_HOOK_UNAVAILABLE" || err.Error() != "ARTIFACT_HOOK_UNAVAILABLE: contract refused" {
		t.Fatalf("lost non-nil cause: %v", err)
	}
}
