package pluginserver

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestCodeAttestRegistered(t *testing.T) {
	root := t.TempDir()
	p, err := weftlocal.New(filepath.Join(root, "store.db"), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r := NewRegistry()
	RegisterPluginHandlers(r, p)
	for _, action := range []string{"attest", "attest_task"} {
		extract := requestOrders[key("code", action)]
		if extract == nil || !extract(transport.Request{}).global {
			t.Errorf("code.%s lacks explicit global ordering", action)
		}
	}
	// A malformed list reaches the attestation decoder before any store access.
	args := json.RawMessage(`{"project_id":"p","release_id":"r","input_id":"i","reviewer_id":"reader","reviewer_kind":"human","disposition":"approved","summary":"Checked files","findings":{}}`)
	_, err = r.HandleRequest(t.Context(), "", "code", "attest", args)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || !strings.Contains(refusal.Message, "findings must be a JSON array") {
		t.Fatalf("expected findings decoder refusal, got %v", err)
	}
}
