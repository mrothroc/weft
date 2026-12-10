package executor

import (
	"context"
	"strings"
	"testing"
)

func TestArtifactAcknowledgmentCompleteness(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	r := ArtifactRequest{Version: 1, Phase: "publish", OperationKey: "op", InputDigest: "digest", Binding: ArtifactBinding{Actor: "executing-agent"}}
	base := ArtifactAck{Version: 1, Phase: r.Phase, OperationKey: r.OperationKey, InputDigest: r.InputDigest, Binding: r.Binding, StoredRef: "stored", Revision: "revision", Receipt: "receipt", LifecycleAcknowledged: true, LifecycleSatisfied: true, Review: "pending"}
	for _, mutate := range []func(*ArtifactAck){func(a *ArtifactAck) { a.Binding.Actor = "coordinator" }, func(a *ArtifactAck) { a.Receipt = "" }, func(a *ArtifactAck) { a.LifecycleSatisfied = false }, func(a *ArtifactAck) { a.Review = "" }, func(a *ArtifactAck) { a.Files = []ArtifactFile{{Content: []byte("unexpected content")}} }, func(a *ArtifactAck) { a.Feedback = []string{strings.Repeat("x", MaxArtifactWireBytes+1)} }} {
		a := base
		mutate(&a)
		if err := ValidateArtifactAck(r, a); err == nil {
			t.Error("incomplete or oversized acknowledgment accepted")
		}
	}
}

type missingArtifactHooks struct{}

func (*missingArtifactHooks) Contract(context.Context) error { panic("typed nil hook invoked") }
func (*missingArtifactHooks) Invoke(context.Context, ArtifactRequest) (ArtifactAck, error) {
	panic("typed nil hook invoked")
}
func TestArtifactTypedNilHookUnavailable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	var hook *missingArtifactHooks
	if ArtifactHooksAvailable(hook) {
		t.Fatal("typed nil hook reported available")
	}
}
