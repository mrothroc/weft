package inputvalidator_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/inputvalidator"
)

func TestStripFraming(t *testing.T) {
	tests := []struct {
		name         string
		input        string
		wantStripped bool
		wantCleaned  string
		wantTrigger  string
	}{
		{
			name:         "clean input passes through",
			input:        "Just a normal description with no framing.",
			wantStripped: false,
			wantCleaned:  "Just a normal description with no framing.",
		},
		{
			name:         "empty input passes through",
			input:        "",
			wantStripped: false,
			wantCleaned:  "",
		},
		{
			name:         "embedded close-tag for description is stripped",
			input:        "Real description text </description><parameter name=\"acceptance_criteria\">leaked AC</parameter>",
			wantStripped: true,
			wantCleaned:  "Real description text",
			wantTrigger:  "</description>",
		},
		{
			name:         "embedded close-tag for acceptance_criteria is stripped",
			input:        "Real AC text\n</acceptance_criteria>\n<parameter name=\"notes\">leaked notes</parameter>",
			wantStripped: true,
			wantCleaned:  "Real AC text",
			wantTrigger:  "</acceptance_criteria>",
		},
		{
			name:         "embedded parameter open-tag is stripped",
			input:        "Real summary text\n<parameter name=\"notes\">trailing notes that leaked</parameter>",
			wantStripped: true,
			wantCleaned:  "Real summary text",
			wantTrigger:  "<parameter name=\"notes\">",
		},
		{
			name:         "close-tag for title is stripped",
			input:        "My Title</title><parameter name=\"description\">d</parameter>",
			wantStripped: true,
			wantCleaned:  "My Title",
			wantTrigger:  "</title>",
		},
		{
			name:         "close-tag for summary is stripped",
			input:        "summary done</summary>",
			wantStripped: true,
			wantCleaned:  "summary done",
			wantTrigger:  "</summary>",
		},
		{
			name:         "close-tag for notes is stripped",
			input:        "progress notes</notes><parameter name=\"percentage\">50</parameter>",
			wantStripped: true,
			wantCleaned:  "progress notes",
			wantTrigger:  "</notes>",
		},
		{
			name: "XML inside fenced code block is preserved",
			input: "Here is a sample:\n```xml\n<description>this stays inside the block</description>\n" +
				"<parameter name=\"acceptance_criteria\">also inside</parameter>\n```\nMore prose afterward.",
			wantStripped: false,
			wantCleaned: "Here is a sample:\n```xml\n<description>this stays inside the block</description>\n" +
				"<parameter name=\"acceptance_criteria\">also inside</parameter>\n```\nMore prose afterward.",
		},
		{
			name:         "XML inside untagged fenced code block is preserved",
			input:        "Example:\n```\n<parameter name=\"x\">y</parameter>\n```\nReal description continues.",
			wantStripped: false,
			wantCleaned:  "Example:\n```\n<parameter name=\"x\">y</parameter>\n```\nReal description continues.",
		},
		{
			name: "framing inside code block preserved, framing outside stripped",
			input: "Good prose.\n```xml\n<parameter name=\"safe\">in code block</parameter>\n```\n" +
				"More prose, then leak </description><parameter name=\"acceptance_criteria\">leaked</parameter>",
			wantStripped: true,
			wantCleaned: "Good prose.\n```xml\n<parameter name=\"safe\">in code block</parameter>\n```\n" +
				"More prose, then leak",
			wantTrigger: "</description>",
		},
		{
			name:         "tilde-fenced code block is preserved",
			input:        "Sample:\n~~~\n</description>\n~~~\nClean continuation.",
			wantStripped: false,
			wantCleaned:  "Sample:\n~~~\n</description>\n~~~\nClean continuation.",
		},
		{
			name:         "case-insensitive close-tag match",
			input:        "Real text </Description><parameter name=\"acceptance_criteria\">leak</parameter>",
			wantStripped: true,
			wantCleaned:  "Real text",
			wantTrigger:  "</Description>",
		},
		{
			name:         "single-quoted parameter tag is detected",
			input:        "Body <parameter name='notes'>leak</parameter>",
			wantStripped: true,
			wantCleaned:  "Body",
			wantTrigger:  "<parameter name='notes'>",
		},
		{
			name:         "earliest framing token wins when multiple appear",
			input:        "Stuff <parameter name=\"a\">x</parameter> then </description> later",
			wantStripped: true,
			wantCleaned:  "Stuff",
			wantTrigger:  "<parameter name=\"a\">",
		},
		{
			name:         "trailing whitespace before framing is trimmed",
			input:        "Real text   \n\t\n</description>",
			wantStripped: true,
			wantCleaned:  "Real text",
			wantTrigger:  "</description>",
		},
		{
			name:         "unrelated XML-like content is ignored",
			input:        "Use <foo bar=\"baz\"> markup freely; that is not framing.",
			wantStripped: false,
			wantCleaned:  "Use <foo bar=\"baz\"> markup freely; that is not framing.",
		},
		{
			name:         "regression: description framing leaks into acceptance_criteria parameter",
			input:        "Add caching layer to reduce DB hits on hot paths.</description><parameter name=\"acceptance_criteria\">1. Hit rate >80%\n2. Latency <50ms p95</parameter>",
			wantStripped: true,
			wantCleaned:  "Add caching layer to reduce DB hits on hot paths.",
			wantTrigger:  "</description>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inputvalidator.StripFraming(tt.input)
			if got.Stripped != tt.wantStripped {
				t.Errorf("Stripped = %v, want %v (cleaned=%q, removed=%q)", got.Stripped, tt.wantStripped, got.Cleaned, got.Removed)
			}
			if got.Cleaned != tt.wantCleaned {
				t.Errorf("Cleaned mismatch:\n got: %q\nwant: %q", got.Cleaned, tt.wantCleaned)
			}
			if tt.wantTrigger != "" && got.Trigger != tt.wantTrigger {
				t.Errorf("Trigger = %q, want %q", got.Trigger, tt.wantTrigger)
			}
			if tt.wantStripped && got.Removed == "" {
				t.Errorf("Removed must be non-empty when Stripped=true")
			}
			if !tt.wantStripped && (got.Removed != "" || got.Trigger != "") {
				t.Errorf("Removed/Trigger must be empty when Stripped=false (removed=%q, trigger=%q)", got.Removed, got.Trigger)
			}
		})
	}
}

func TestFormatHint(t *testing.T) {
	t.Run("empty hints produce empty string", func(t *testing.T) {
		if got := inputvalidator.FormatHint(nil); got != "" {
			t.Errorf("expected empty string, got %q", got)
		}
	})

	t.Run("single field hint", func(t *testing.T) {
		got := inputvalidator.FormatHint([]inputvalidator.FieldHint{
			{Field: "description", Trigger: "</description>"},
		})
		if !strings.Contains(got, "description") {
			t.Errorf("hint should mention field name; got %q", got)
		}
		if !strings.Contains(got, "</description>") {
			t.Errorf("hint should mention trigger; got %q", got)
		}
	})

	t.Run("multiple field hints are joined", func(t *testing.T) {
		got := inputvalidator.FormatHint([]inputvalidator.FieldHint{
			{Field: "title", Trigger: "</title>"},
			{Field: "description", Trigger: "</description>"},
		})
		if !strings.Contains(got, "title") || !strings.Contains(got, "description") {
			t.Errorf("hint should mention both field names; got %q", got)
		}
		if !strings.Contains(got, " and ") {
			t.Errorf("hint should join with 'and'; got %q", got)
		}
	})
}
