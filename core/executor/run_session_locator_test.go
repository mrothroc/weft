package executor

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Vectors are fixed literals computed outside the helper (shasum -a 256 over the
// exact bytes), so a helper that drifts cannot also move its own expectation.
func TestRetainedSessionSegmentEncoding(t *testing.T) {
	const source = "/src/project"
	root := filepath.Join(source, ".weft", "run-sessions")
	for _, tc := range []struct{ id, segment string }{
		{"0f8fad5b-d9cb-469f-a165-70867728950e", "0f8fad5b-d9cb-469f-a165-70867728950e"},
		{"0F8FAD5B-D9CB-469F-A165-70867728950E", "r-eab71d85f464ccc6dfe429c04f572c15d43268524aadbed7f544135974109579"},
		{"../../../outside-source", "r-5ab50b454bc987731ba8f35f9e9b75655e618489a5331f6112dea79cd4df327e"},
		{"a/b", "r-c14cddc033f64b9dea80ea675cf280a015e672516090a5626781153dc68fea11"},
		{`a\b`, "r-c62016d0f8ee333350283fd879b50b692932e932794e5d686f7d37d67484e199"},
		{"run-a", "r-66b1eb530fb748a4f238f08cb2d42e447d5ab5f350d6cf89623200d5332a6920"},
		{"Run-A", "r-ea6a5e891a16fbc9d6ed55176e121340fa1b49baa45a92f71ca6ba0916e03a2c"},
		{" run-a", "r-70a6763dad3d14fff020a1e53b1163192b5c732d4bbf20e946fa95a7aa6b56d3"},
		{"run-é", "r-207a6e72b1d2e754bf710af7060c0899b1cb9351e5fe508ad36f8cdf3658dd33"},
		{"run-é", "r-0491e2099d070cb682d4811b22a813366604b6a080c8810d27f4084932880029"},
		{"r-0000000000000000000000000000000000000000000000000000000000000000", "r-1475e7f455fbe55125ba11c90621a3cf46bc577da8dee7aa4b4fb392ab9518ef"},
	} {
		got, err := RetainedSessionDirectory(source, tc.id)
		if err != nil || got != filepath.Join(root, tc.segment) {
			t.Fatalf("%q: segment=%q err=%v, want %q", tc.id, strings.TrimPrefix(got, root+"/"), err, tc.segment)
		}
	}
	for _, id := range []string{".", "..", "/", "/abs/run", "C:run", "a:b", "x\ty", strings.Repeat("x", 4096), "{0f8fad5b-d9cb-469f-a165-70867728950e}", "0f8fad5b-d9cb-469f-a165-70867728950e "} {
		got, err := RetainedSessionDirectory(source, id)
		if err != nil || filepath.Dir(got) != root || !strings.HasPrefix(filepath.Base(got), "r-") || len(filepath.Base(got)) != 66 {
			t.Fatalf("%q: derived %q err=%v, want one bounded r-hex segment", id, got, err)
		}
	}
	for name, id := range map[string]string{"blank": "", "spaces": " \t", "nul": "a\x00b", "invalid utf-8": "a\xffb"} {
		if got, err := RetainedSessionDirectory(source, id); !errors.Is(err, ErrContinuityBindingMismatch) {
			t.Fatalf("%s: accepted %q", name, got)
		}
	}
	for _, src := range []string{"", "relative/src", "/src/project/", "/src/../src/project", "/src/./project"} {
		if got, err := RetainedSessionDirectory(src, "run-a"); !errors.Is(err, ErrContinuityBindingMismatch) {
			t.Fatalf("source %q accepted: %q", src, got)
		}
	}
}

func TestValidateRetainedSessionDirectoryIsExact(t *testing.T) {
	const source = "/src/project"
	expected, err := RetainedSessionDirectory(source, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateRetainedSessionDirectory(source, "a/b", expected); err != nil {
		t.Fatalf("exact locator refused: %v", err)
	}
	other, _ := RetainedSessionDirectory(source, "0f8fad5b-d9cb-469f-a165-70867728950e")
	for name, directory := range map[string]string{
		"raw join":       filepath.Join(source, ".weft", "run-sessions", "a/b"),
		"sibling prefix": expected + "x",
		"root equal":     filepath.Join(source, ".weft", "run-sessions"),
		"nested":         filepath.Join(expected, "c"),
		"another run":    other,
		"other source":   strings.Replace(expected, "/src/project", "/src/other", 1),
		"trailing slash": expected + "/",
		"empty":          "",
	} {
		if err := ValidateRetainedSessionDirectory(source, "a/b", directory); !errors.Is(err, ErrContinuityBindingMismatch) {
			t.Fatalf("%s: %q accepted", name, directory)
		}
	}
}
