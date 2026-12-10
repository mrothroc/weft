package pluginserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
)

// This transport adapter invokes the production plugin protocol handlers. It
// does not replace extraction, augmentation or stock section rendering.
type promptProtocol struct{ registry *Registry }

func (p promptProtocol) RouteDaemon(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	raw, err := p.registry.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)
	return &plugin.Response{Result: raw}, err
}
func TestSharedPromptProtocolSections(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	RegisterDaemonPromptHandlers(r, nil)
	extractor := runcomposition.NewPluginPromptContextBackend(promptProtocol{r})
	for _, criteria := range []string{"", "fixture acceptance"} {
		raw, err := json.Marshal(map[string]any{"task": map[string]string{"title": "fixture", "description": "body"}, "context": map[string]any{"extra": map[string]string{"weft-local.acceptance_criteria": criteria}}})
		if err != nil {
			t.Fatal(err)
		}
		fields := extractor.Extract(raw)
		if strings.Contains(fields.AcceptanceBlock, "## Acceptance Criteria") != (criteria != "") {
			t.Fatalf("stock conditional section changed: %+v", fields)
		}
		augmented := extractor.Augment(raw, "", "fixture", fields.AcceptanceBlock+"\nbody")
		if !strings.Contains(extractor.Extract(augmented).Description, criteria) {
			t.Fatalf("provider augmentation lost section: %s", augmented)
		}
	}
}
