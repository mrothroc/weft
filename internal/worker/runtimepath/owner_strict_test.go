//go:build darwin || linux

package runtimepath

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnerCaseVariantOverride(t *testing.T) {
	layout, target := ownerTestLayout(t)
	reg, err := RegisterOwner(t.Context(), layout, OwnerTarget{Kind: OwnerWorkspace, Path: target})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(reg.view.Record)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw[:len(raw)-1], []byte(`,"VERSION":2}`)...)
	if err := os.WriteFile(filepath.Join(layout.Root, filepath.FromSlash(reg.view.Path)), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOwners(layout); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
