package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestExternalEffectStoreFenceUnsupportedPlatformRefusesExplicitly(t *testing.T) {
	_, ws := resultFixture(t)
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		t.Fatal("unsupported object-store fence admitted the engine")
		return gate.StageOutput{}, nil
	}}
	ctx := context.WithValue(t.Context(), effectStorePlatformSupportOverrideKey{}, false)
	_, err := executeObservedFixture(ctx, ctx, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var unavailable *ExternalEffectCheckError
	if !errors.As(err, &unavailable) {
		t.Fatalf("unsupported object-store fence = %v, want ExternalEffectCheckError", err)
	}
	if !errors.Is(err, errEffectStorePlatformUnsupported) {
		t.Fatalf("unsupported object-store fence cause = %v, want errEffectStorePlatformUnsupported", err)
	}
	if errors.Is(err, errEffectStoreChanged) {
		t.Fatalf("unsupported object-store fence reported store movement: %v", err)
	}
	if engine.calls != 0 {
		t.Fatalf("unsupported object-store fence entered engine %d times", engine.calls)
	}
	if unavailable.Evidence.Reason != "platform_unsupported" {
		t.Fatalf("unsupported object-store fence reason = %q, want platform_unsupported", unavailable.Evidence.Reason)
	}
	message := strings.ToLower(err.Error())
	if !strings.Contains(message, "platform") || !strings.Contains(message, "unsupported") {
		t.Fatalf("unsupported object-store fence lacks explicit reason: %v", err)
	}
}
