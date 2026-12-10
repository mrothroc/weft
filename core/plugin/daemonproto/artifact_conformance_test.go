package daemonproto_test

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
)

func TestArtifactConformance(t *testing.T) {
	conformancetest.RunArtifactHooks(t, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		contract := daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"opaque"}, Extensions: append([]string{daemonproto.ArtifactFindingsExtension}, daemonproto.ArtifactDistinctActorExtensions()...)}
		return json.Marshal(contract)
	})
}
