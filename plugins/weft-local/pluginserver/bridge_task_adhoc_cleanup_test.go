package pluginserver

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestTaskCoordEmptyRefusalHasMeaningfulError(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	original := f.adapter.Call
	f.adapter.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		response, err := original(ctx, method, raw)
		if err != nil {
			return nil, err
		}
		var receipt daemonproto.AdhocEffectResult
		if err := json.Unmarshal(response, &receipt); err != nil {
			return nil, err
		}
		if receipt.Receipt.Phase != "refused" {
			t.Fatalf("fixture did not commit a refusal: %+v", receipt)
		}
		receipt.Receipt.Refusal = ""
		return json.Marshal(receipt)
	}
	p, err := f.adapter.Request("state", map[string]string{"from": "claimed", "state": "invalid"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.adapter.Execute(t.Context(), p)
	if err == nil {
		t.Fatalf("empty policy refusal: %v", err)
	}
}
