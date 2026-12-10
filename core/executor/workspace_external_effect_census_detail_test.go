package executor

import (
	"fmt"
	"strings"
	"testing"
)

func TestEffectOwnedBatchRejectsWrongHash(t *testing.T) {
	const id = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	ids := []string{id}
	objects := map[string]string{id: "blob"}
	valid := strings.NewReader(fmt.Sprintf("%s blob 0\n\n", id))
	if _, err := readEffectBatch(valid, "sha1", ids, objects); err != nil {
		t.Fatalf("batch control rejected: %v", err)
	}
	wrong := strings.NewReader(fmt.Sprintf("%s blob 1\nx\n", id))
	if _, err := readEffectBatch(wrong, "sha1", ids, objects); err == nil || err.Error() != "owned object hash mismatch" {
		t.Fatalf("batch accepted valid bytes under the wrong object ID: %v", err)
	}
}
