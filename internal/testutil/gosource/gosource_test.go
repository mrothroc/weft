package gosource_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/gosource"
)

const sampleSource = `package sample

// LeadingComment mentions forbiddenword.
func Do() string {
	// inline forbiddenword comment
	return "kept" /* trailing forbiddenword */
}
`

func TestParseFile_ReturnsASTWithImports(t *testing.T) {
	src := []byte("package sample\n\nimport \"fmt\"\n\nvar _ = fmt.Sprint\n")
	file, err := gosource.ParseFile("sample.go", src)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if len(file.Imports) != 1 {
		t.Fatalf("len(Imports) = %d, want 1", len(file.Imports))
	}
	if got := strings.Trim(file.Imports[0].Path.Value, `"`); got != "fmt" {
		t.Errorf("import path = %q, want fmt", got)
	}
}

func TestParseFile_ReturnsErrorOnInvalidSource(t *testing.T) {
	if _, err := gosource.ParseFile("bad.go", []byte("not go source")); err == nil {
		t.Fatal("ParseFile on invalid source: err = nil, want parse error")
	}
}

func TestMaskComments_BlanksCommentBytesOnly(t *testing.T) {
	masked, err := gosource.MaskComments("sample.go", []byte(sampleSource))
	if err != nil {
		t.Fatalf("MaskComments: %v", err)
	}
	got := string(masked)
	if strings.Contains(got, "forbiddenword") {
		t.Errorf("masked source still contains comment text:\n%s", got)
	}
	if !strings.Contains(got, `return "kept"`) {
		t.Errorf("masked source lost non-comment code:\n%s", got)
	}
	if gotLines, wantLines := strings.Count(got, "\n"), strings.Count(sampleSource, "\n"); gotLines != wantLines {
		t.Errorf("masking changed line count: got %d, want %d", gotLines, wantLines)
	}
	if len(masked) != len(sampleSource) {
		t.Errorf("masking changed byte length: got %d, want %d", len(masked), len(sampleSource))
	}
}

func TestMaskComments_DoesNotMutateInput(t *testing.T) {
	src := []byte(sampleSource)
	if _, err := gosource.MaskComments("sample.go", src); err != nil {
		t.Fatalf("MaskComments: %v", err)
	}
	if string(src) != sampleSource {
		t.Error("MaskComments mutated its input slice")
	}
}

func TestMaskComments_ReturnsErrorOnInvalidSource(t *testing.T) {
	if _, err := gosource.MaskComments("bad.go", []byte("not go source")); err == nil {
		t.Fatal("MaskComments on invalid source: err = nil, want parse error")
	}
}
