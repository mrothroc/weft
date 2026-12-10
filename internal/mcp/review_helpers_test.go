package mcp

import (
	"testing"
)

func TestNormalizeReviewSource(t *testing.T) {
	tests := []struct {
		name       string
		source     string
		gate       string
		wantMode   string
		wantTrust  string
		wantKind   string
		wantSource string
	}{
		{name: "local", source: "local", wantMode: "local", wantTrust: "deterministic", wantKind: "", wantSource: "local"},
		{name: "cloud plan", source: "cloud:plan_review", wantMode: "cloud", wantTrust: "remote", wantKind: "plan", wantSource: "cloud:plan_review"},
		{name: "gate fallback", gate: "code-review", wantMode: "local", wantTrust: "deterministic", wantKind: "code", wantSource: "code-review"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeReviewSource(tt.source, tt.gate)
			if got.Mode != tt.wantMode || got.Trust != tt.wantTrust || got.ReviewKind != tt.wantKind || got.Source != tt.wantSource {
				t.Fatalf("NormalizeReviewSource(%q,%q) = %+v", tt.source, tt.gate, got)
			}
		})
	}
}
