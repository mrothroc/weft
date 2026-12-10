package install

import (
	"strings"
	"testing"
)

// TestProvenanceHeaderString checks the exact wording of the
// provenance comment. Operators and scrapers parse it; the format is a
// stable contract.
func TestProvenanceHeaderString(t *testing.T) {
	cases := []struct {
		name string
		h    provenanceHeader
		want string
	}{
		{
			name: "stem unchanged",
			h: provenanceHeader{
				SourcePlugin:     "weft-platform",
				SourceID:         "custom-workflow",
				RequestedStem:    "custom-workflow",
				FinalStem:        "custom-workflow",
				ContentHashShort: "sha256:abcdef012345",
			},
			want: "<!-- weft-managed: source=weft-platform/custom-workflow stem=custom-workflow hash=sha256:abcdef012345 -->",
		},
		{
			name: "stem renamed by namespace",
			h: provenanceHeader{
				SourcePlugin:     "p1",
				SourceID:         "x",
				RequestedStem:    "x",
				FinalStem:        "p1-x",
				ContentHashShort: "sha256:000000000000",
			},
			want: "<!-- weft-managed: source=p1/x stem=x→p1-x hash=sha256:000000000000 -->",
		},
		{
			name: "empty final stem",
			h: provenanceHeader{
				SourcePlugin:     "p",
				SourceID:         "i",
				RequestedStem:    "i",
				ContentHashShort: "sha256:zz",
			},
			want: "<!-- weft-managed: source=p/i stem=i hash=sha256:zz -->",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.h.String()
			if got != tc.want {
				t.Errorf("got\n  %q\nwant\n  %q", got, tc.want)
			}
		})
	}
}

// TestSplitFrontmatter exercises the parser used by per-file adapters.
func TestSplitFrontmatter(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		wantFM   string
		wantBody string
	}{
		{
			name:     "simple frontmatter",
			in:       "---\nname: foo\ndescription: bar\n---\n# Body\n",
			wantFM:   "name: foo\ndescription: bar\n",
			wantBody: "# Body\n",
		},
		{
			name:     "no frontmatter",
			in:       "# Hello\n",
			wantFM:   "",
			wantBody: "# Hello\n",
		},
		{
			name:     "unterminated frontmatter",
			in:       "---\nname: foo\n# never closes\n",
			wantFM:   "",
			wantBody: "---\nname: foo\n# never closes\n",
		},
		{
			name:     "leading three dashes that aren't frontmatter",
			in:       "--- not a frontmatter line\nbody\n",
			wantFM:   "",
			wantBody: "--- not a frontmatter line\nbody\n",
		},
		{
			name:     "empty frontmatter",
			in:       "---\n---\n# body\n",
			wantFM:   "",
			wantBody: "# body\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fm, body := splitFrontmatter([]byte(tc.in))
			if string(fm) != tc.wantFM {
				t.Errorf("frontmatter:\n  got  %q\n  want %q", fm, tc.wantFM)
			}
			if string(body) != tc.wantBody {
				t.Errorf("body:\n  got  %q\n  want %q", body, tc.wantBody)
			}
		})
	}
}

// TestRenderWithProvenanceShape checks the high-level structure of the
// renderer's output: frontmatter fence, provenance line, blank line,
// body, trailing newline.
func TestRenderWithProvenanceShape(t *testing.T) {
	out := renderWithProvenance([]byte("name: foo\n"), []byte("# body\n"), provenanceHeader{
		SourcePlugin:     "p",
		SourceID:         "i",
		RequestedStem:    "s",
		ContentHashShort: "sha256:abc",
	})
	got := string(out)
	wantPrefix := "---\nname: foo\n---\n<!-- weft-managed: source=p/i stem=s hash=sha256:abc -->\n\n# body\n"
	if got != wantPrefix {
		t.Errorf("render shape:\n  got  %q\n  want %q", got, wantPrefix)
	}
}

// TestRenderWithProvenanceNoFrontmatter checks the no-frontmatter
// path: provenance leads the file directly.
func TestRenderWithProvenanceNoFrontmatter(t *testing.T) {
	out := renderWithProvenance(nil, []byte("# body\n"), provenanceHeader{
		SourcePlugin:     "p",
		SourceID:         "i",
		RequestedStem:    "s",
		ContentHashShort: "sha256:0",
	})
	got := string(out)
	if !strings.HasPrefix(got, "<!-- weft-managed:") {
		t.Errorf("expected provenance to lead file, got: %q", got)
	}
}

// TestShortHashTruncates ensures shortHash returns a 12-char hex form.
func TestShortHashTruncates(t *testing.T) {
	got := shortHash("sha256:abcdef0123456789abcdef")
	want := "sha256:abcdef012345"
	if got != want {
		t.Errorf("shortHash: got %q want %q", got, want)
	}
	// Already-short input passes through.
	if shortHash("sha256:abc") != "sha256:abc" {
		t.Errorf("shortHash should pass through short input")
	}
}
