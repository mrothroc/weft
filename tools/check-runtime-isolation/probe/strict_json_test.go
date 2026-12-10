//go:build darwin || linux

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestBaselineCaseVariantOverride(t *testing.T) {
	var out bytes.Buffer
	err := run(t.Context(), []string{"verify", t.TempDir()}, strings.NewReader(`{"census":[],"CENSUS":[]}`), &out)
	if err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
