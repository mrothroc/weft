package runtimeexecutor

import (
	"strings"
	"testing"
)

func TestStringer_RendersExpectedMarkdown(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{
			name: "project",
			in:   ProjectContext{Name: "Foo", Description: "Bar"},
			want: "## Project Context\n- **Project**: Foo\n- **Description**: Bar\n",
		},
		{
			name: "release",
			in:   ReleaseContext{Name: "v1", Description: "First release", Status: "planned"},
			want: "## Release Context\n- **Release**: v1 (planned)\n- **Description**: First release\n",
		},
		{
			name: "design",
			in:   DesignContext{Content: "Use the approved design."},
			want: "## Design Document\nUse the approved design.\n",
		},
		{
			name: "dependency",
			in:   DependencyInfo{TaskID: "t1", Title: "Setup", Status: "completed"},
			want: "## Dependencies\n- **Setup** (t1): completed\n",
		},
		{
			name: "dependencies",
			in: Dependencies{
				{TaskID: "t1", Title: "Setup", Status: "completed"},
				{TaskID: "t2", Title: "Review", Status: "todo"},
			},
			want: "## Dependencies\n- **Setup** (t1): completed\n- **Review** (t2): todo\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.in.(interface{ String() string }).String()
			if got != tt.want {
				t.Fatalf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestDesignContext_StringRendersReviewFeedback pins both halves of the
// revision path: feedback that a NEEDS_REVISION reviewer recorded must reach
// the rendered design section, and an empty field must not fabricate an empty
// "## Review Feedback" header.
func TestDesignContext_StringRendersReviewFeedback(t *testing.T) {
	t.Run("non-empty feedback renders section", func(t *testing.T) {
		got := DesignContext{
			Content:        "Use the approved design.",
			ReviewFeedback: "missing required section \"testing_strategy\"",
		}.String()

		if !strings.Contains(got, "## Review Feedback") {
			t.Fatalf("String() missing Review Feedback header: %q", got)
		}
		if !strings.Contains(got, "missing required section") {
			t.Fatalf("String() drops the feedback text: %q", got)
		}
		if !strings.Contains(got, "## Design Document") {
			t.Fatalf("String() drops the design document: %q", got)
		}
	})

	t.Run("empty feedback omits section", func(t *testing.T) {
		got := DesignContext{Content: "Use the approved design."}.String()

		if strings.Contains(got, "## Review Feedback") {
			t.Fatalf("String() rendered an empty Review Feedback section: %q", got)
		}
		if want := "## Design Document\nUse the approved design.\n"; got != want {
			t.Fatalf("String() = %q, want %q", got, want)
		}
	})
}
