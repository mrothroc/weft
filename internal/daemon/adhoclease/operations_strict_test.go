package adhoclease_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestOperationCaseVariantOverride(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	op := operation(t, "progress")
	op.Payload = []byte(`{"version":1,"kind":"progress","value":{},"KIND":"progress"}`)
	sum := sha256.Sum256(op.Payload)
	op.Digest = hex.EncodeToString(sum[:])
	if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
func TestReceiptCaseVariantOverride(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	op := operation(t, "progress")
	if err := f.store.ApplyLocal(t.Context(), g, op); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(f.store.Receipt(g, op))
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw[:len(raw)-1], []byte(`,"VERSION":1}`)...)
	if _, err := f.db.Exec("UPDATE adhoc_operations SET receipt=? WHERE operation_id=?", raw, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ReadReceipt(t.Context(), g, op); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
