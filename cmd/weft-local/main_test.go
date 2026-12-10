package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestResolveExportEnabled(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		want     bool
		wantWarn string
	}{
		{
			name: "unset",
			want: false,
		},
		{
			name: "enabled true",
			raw:  `{"strings":{"export.enabled":"true"}}`,
			want: true,
		},
		{
			name: "enabled false",
			raw:  `{"strings":{"export.enabled":"false"}}`,
			want: false,
		},
		{
			name: "missing key",
			raw:  `{"strings":{"other":"true"}}`,
			want: false,
		},
		{
			name:     "malformed json",
			raw:      `{"strings":`,
			want:     false,
			wantWarn: "WEFT_PLUGIN_CONFIG",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("WEFT_PLUGIN_CONFIG", tt.raw)

			var warn bytes.Buffer
			got := resolveExportEnabledFrom(os.Getenv("WEFT_PLUGIN_CONFIG"), &warn)
			if got != tt.want {
				t.Fatalf("resolveExportEnabledFrom() = %v, want %v", got, tt.want)
			}
			if tt.wantWarn == "" {
				if warn.Len() != 0 {
					t.Fatalf("warning = %q, want none", warn.String())
				}
			} else if !strings.Contains(warn.String(), tt.wantWarn) {
				t.Fatalf("warning = %q, want substring %q", warn.String(), tt.wantWarn)
			}
		})
	}
}

func TestResolveReviewRootsFrom(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		want     []string
		wantWarn string
	}{
		{name: "empty env", raw: "", want: nil},
		{name: "missing key", raw: `{"strings":{"export.enabled":"true"}}`, want: nil},
		{
			name: "single root",
			raw:  `{"string_slices":{"review_roots":["/work/a"]}}`,
			want: []string{"/work/a"},
		},
		{
			name: "multiple roots preserve order",
			raw:  `{"string_slices":{"review_roots":["/work/a","/work/b"]}}`,
			want: []string{"/work/a", "/work/b"},
		},
		{
			name:     "invalid json ignored with warning",
			raw:      `{not json`,
			want:     nil,
			wantWarn: "review_roots ignored",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warn bytes.Buffer
			got := resolveReviewRootsFrom(tt.raw, &warn)
			if len(got) != len(tt.want) {
				t.Fatalf("resolveReviewRootsFrom() = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("resolveReviewRootsFrom()[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
			if tt.wantWarn != "" && !strings.Contains(warn.String(), tt.wantWarn) {
				t.Fatalf("warning = %q, want contains %q", warn.String(), tt.wantWarn)
			}
		})
	}
}

func TestResolveListPageBudgetFrom(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raw   string
		want  int
		warns bool
	}{
		{name: "unset", raw: `{}`, want: 8 << 20},
		{name: "minimum", raw: `{"strings":{"list.max_page_bytes":"1024"}}`, want: 1024},
		{name: "maximum", raw: `{"strings":{"list.max_page_bytes":"15728640"}}`, want: 15 << 20},
		{name: "below minimum", raw: `{"strings":{"list.max_page_bytes":"1023"}}`, want: 8 << 20, warns: true},
		{name: "above maximum", raw: `{"strings":{"list.max_page_bytes":"15728641"}}`, want: 8 << 20, warns: true},
		{name: "not decimal", raw: `{"strings":{"list.max_page_bytes":"8MiB"}}`, want: 8 << 20, warns: true},
		{name: "malformed snapshot", raw: "{", want: 8 << 20, warns: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var warn bytes.Buffer
			if got := resolveListPageBudgetFrom(tc.raw, &warn); got != tc.want || (warn.Len() != 0) != tc.warns {
				t.Fatalf("budget=%d warning=%q, want %d with warning=%t", got, warn.String(), tc.want, tc.warns)
			}
		})
	}
}
