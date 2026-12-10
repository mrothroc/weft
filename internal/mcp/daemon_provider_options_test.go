package mcp

import (
	"strings"
	"testing"
)

func TestDispatchProviderOptionsErrorsOmitInput(t *testing.T) {
	for _, raw := range []string{
		`["private-value"]`,
		`{"private-key":{"inner":"private-value"}}`,
	} {
		_, err := ParseProviderOptions(raw)
		if err == nil || strings.Contains(err.Error(), "private-") {
			t.Fatalf("caller refusal missing or contains input: %v", err)
		}
	}
}
