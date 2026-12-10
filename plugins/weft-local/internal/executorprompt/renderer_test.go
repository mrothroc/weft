package executorprompt

import (
	"reflect"
	"testing"
)

func TestRenderer_RenderSectionsAcceptanceCriteria(t *testing.T) {
	got := New().RenderSections("**Behavioral:**\n- go test ./... passes")
	want := []string{"## Acceptance Criteria\n**Behavioral:**\n- go test ./... passes"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RenderSections() = %#v, want %#v", got, want)
	}
}

func TestRenderer_RenderSectionsEmptyAcceptanceCriteria(t *testing.T) {
	got := New().RenderSections("")
	if got != nil {
		t.Fatalf("RenderSections() = %#v, want nil", got)
	}
}

func TestRenderer_RenderAcceptanceBlock(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "AC", want: "## Acceptance Criteria\nAC"},
		{name: "trimmed", in: "  AC  ", want: "## Acceptance Criteria\nAC"},
		{name: "empty", in: "", want: ""},
		{name: "whitespace", in: "  ", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := New().RenderAcceptanceBlock(tt.in); got != tt.want {
				t.Fatalf("RenderAcceptanceBlock(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
