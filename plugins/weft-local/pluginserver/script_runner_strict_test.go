package pluginserver

import (
	"errors"
	"strings"
	"testing"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestScriptFindingCaseVariantOverride(t *testing.T) {
	t.Parallel()
	if _, err := decodeScriptFindings([]byte(`{"type":"x","description":"x","severity":"LOW","SEVERITY":"HIGH"}`)); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
func TestBridgeStrictErrorClassification(t *testing.T) {
	t.Parallel()
	err := bridgeError(&jsonstrict.Error{Rule: "fold_duplicate", Path: "$"})
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.Details["error_kind"] != "strict_json_upgrade_required" {
		t.Fatalf("bridge lost strict refusal: %v", err)
	}
}
