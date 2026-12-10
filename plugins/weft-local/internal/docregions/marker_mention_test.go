package docregions

import (
	"strings"
	"testing"
)

// containsMarkerToken deliberately makes any line carrying the marker token a
// candidate, so a near-miss declaration (a real marker typed slightly wrong)
// cannot silently become prose. The cost is that an unfenced MENTION of the
// syntax is reported too. These tests keep the detection and pin that the
// finding tells an author who only meant to mention the syntax how to do so,
// instead of recommending the very string that was flagged.
func TestMalformedMarkerGuidanceNamesTheCodeBlockExemption(t *testing.T) {
	const mention = "Wrap a generated region in `<!-- weft:generated id=ID -->` markers.\n"

	t.Run("unfenced mention is still reported, with the exemption named", func(t *testing.T) {
		_, findings := parseRegions("docs/example.md", []byte(mention))
		f := onlyFinding(t, findings, "malformed_marker")
		if f.Severity != "HIGH" {
			t.Fatalf("severity = %q, want HIGH", f.Severity)
		}
		for _, want := range []string{
			"fenced code block",
			"indented code block",
			"inline code span does not exempt",
			"'<!-- weft:generated id=ID -->'",
		} {
			if !strings.Contains(f.Recommendation, want) {
				t.Errorf("recommendation %q does not contain %q", f.Recommendation, want)
			}
		}
		if !strings.Contains(f.Description, "line 1") || !strings.Contains(f.Description, "weft:generated") {
			t.Errorf("description %q does not name the line and the token it matched", f.Description)
		}
	})

	// Following the new advice produces a tree that passes.
	for name, body := range map[string]string{
		"fenced":   "Wrap a generated region in markers:\n\n```text\n<!-- weft:generated id=ID -->\n```\n",
		"tilde":    "~~~\n" + mention + "~~~\n",
		"indented": "Wrap a generated region in markers:\n\n    <!-- weft:generated id=ID -->\n",
	} {
		t.Run("mention inside "+name+" code passes", func(t *testing.T) {
			regions, findings := parseRegions("docs/example.md", []byte(body))
			if len(findings) != 0 || len(regions) != 0 {
				t.Fatalf("regions=%+v findings=%+v, want none", regions, findings)
			}
		})
	}

	// Positive controls: genuine near-miss declarations still fail closed.
	for name, body := range map[string]string{
		"missing space before close": "<!-- weft:generated id=a-->\nbody\n",
		"missing space after open":   "<!--weft:generated id=a -->\nbody\n",
		"bad id":                     "<!-- weft:generated id=-a -->\nbody\n",
		"near-miss close":            "<!-- /weft:generated  id=a -->\n",
	} {
		t.Run("near miss "+name+" is reported", func(t *testing.T) {
			_, findings := parseRegions("docs/example.md", []byte(body))
			onlyFinding(t, findings, "malformed_marker")
			if finishReport("verify", findings).ExitCode != ExitPolicy {
				t.Fatalf("near-miss exit = %d, want %d", finishReport("verify", findings).ExitCode, ExitPolicy)
			}
		})
	}
}

func onlyFinding(t *testing.T, findings []Finding, code string) Finding {
	t.Helper()
	if len(findings) != 1 || findings[0].Code != code {
		t.Fatalf("findings = %+v, want exactly one %s", findings, code)
	}
	return findings[0]
}
