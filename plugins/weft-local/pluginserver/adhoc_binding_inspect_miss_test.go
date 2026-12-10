package pluginserver

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestAdhocBindingInspectDistinguishesMissingReceipt(t *testing.T) {
	f := newCoordFixture(t)
	issued := f.issue(t, f.request(t, "reserve"))
	raw, err := json.Marshal(issued)
	if err != nil {
		t.Fatal(err)
	}
	before := f.count(t, "adhoc_effect_consumptions")
	_, err = f.adapter.Call(t.Context(), daemonproto.MethodTaskAdhocInspect, raw)
	var refusal interface{ ErrorKind() string }
	if !errors.As(err, &refusal) {
		t.Fatalf("expected a typed refusal, got %v", err)
	}
	if kind := refusal.ErrorKind(); kind != "adhoc_reference_receipt_missing" {
		t.Fatalf("expected adhoc_reference_receipt_missing, got %s", kind)
	}
	if count := f.count(t, "adhoc_effect_consumptions"); count != before {
		t.Fatalf("inspection wrote a consumption: %d -> %d", before, count)
	}
	t.Log("provider returned the typed receipt miss with unchanged consumption count")
}
