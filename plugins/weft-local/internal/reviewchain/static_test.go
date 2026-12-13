package reviewchain

import (
	"context"
	"testing"

	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

func staticRequest(t *testing.T, files []reviewer.File) reviewer.Request {
	t.Helper()
	scope := testScope(t)
	scope.Files = files
	q, err := BuildRequest(scope, testIdentity("static"))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestStaticAdapterPass(t *testing.T) {
	content := map[string]string{
		"a.go":      "package a\n\nfunc A() int { return 1 }\n",
		"a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	}
	q := staticRequest(t, []reviewer.File{
		{Path: "a.go", Status: "M", Bytes: 1, SHA256: repeat("a", 64)},
		{Path: "a_test.go", Status: "C", Bytes: 1, SHA256: repeat("b", 64)},
	})
	files := []codegate.CodeFile{{Path: "a.go", Content: content["a.go"]}, {Path: "a_test.go", Content: content["a_test.go"]}}
	out := StaticAdapter{}.Review(context.Background(), ReviewerSpec{ID: "static", Kind: KindStatic}, q, files)
	if out.Verdict == nil || out.Verdict.Disposition != reviewer.StructuralPassed || out.Verdict.TrustKind != "deterministic" {
		t.Fatalf("pass outcome = %+v", out)
	}
	if len(out.Verdict.Findings) != 0 {
		t.Errorf("findings = %+v, want none", out.Verdict.Findings)
	}
}

func TestStaticAdapterVeto(t *testing.T) {
	q := staticRequest(t, []reviewer.File{{Path: "a.go", Status: "M", Bytes: 1, SHA256: repeat("a", 64)}})
	files := []codegate.CodeFile{{Path: "a.go", Content: "package a\n\nvar key = \"AKIAIOSFODNN7EXAMPLE\"\n"}}
	out := StaticAdapter{}.Review(context.Background(), ReviewerSpec{ID: "static", Kind: KindStatic}, q, files)
	if out.Verdict == nil {
		t.Fatalf("veto became no-verdict: %+v", out)
	}
	if out.Verdict.Disposition != reviewer.NeedsRevision {
		t.Fatalf("disposition = %q", out.Verdict.Disposition)
	}
	if len(out.Verdict.Findings) == 0 || out.Verdict.Findings[0].File != "a.go" || out.Verdict.Findings[0].Severity != "CRITICAL" {
		t.Fatalf("findings = %+v", out.Verdict.Findings)
	}
}

func TestStaticAdapterIncomplete(t *testing.T) {
	q := staticRequest(t, []reviewer.File{{Path: "a.go", Status: "M", Bytes: 1, SHA256: repeat("a", 64)}})
	files := []codegate.CodeFile{{Path: "a.go", Content: "package a\nfunc (\n"}}
	out := StaticAdapter{}.Review(context.Background(), ReviewerSpec{ID: "static", Kind: KindStatic}, q, files)
	if out.Verdict != nil || !out.Retryable() || out.Reason == "" {
		t.Fatalf("incomplete outcome = %+v", out)
	}
}

// rosterFindings is fail-closed: a static finding that names no file, or a
// file outside the declared roster, is a retryable inability, never a verdict.
// The deterministic checks set File at emission, so the adapter never parses a
// path back out of a message.
func TestStaticAdapterRefusesUnattributedFinding(t *testing.T) {
	files := []codegate.CodeFile{{Path: "a.go"}}
	if _, ok := rosterFindings([]codegate.Finding{{Severity: "HIGH", Message: "no file"}}, files); ok {
		t.Fatal("empty finding file accepted")
	}
	if _, ok := rosterFindings([]codegate.Finding{{Severity: "HIGH", File: "b.go", Message: "foreign"}}, files); ok {
		t.Fatal("foreign finding file accepted")
	}
	out, ok := rosterFindings([]codegate.Finding{{Severity: "HIGH", File: "a.go", Message: "attributed"}}, files)
	if !ok || len(out) != 1 || out[0].File != "a.go" {
		t.Fatalf("attributed finding refused: %+v %v", out, ok)
	}
}

func repeat(s string, n int) string {
	out := make([]byte, 0, n)
	for len(out) < n {
		out = append(out, s...)
	}
	return string(out[:n])
}
