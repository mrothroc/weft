package process

import (
	"strings"
	"testing"
)

// TestADR0023ArtifactPathRejections pins every path spelling ADR 0023 refuses
// (absolute, drive and network paths, backslashes, empty or dot components,
// "..", expansion syntax) and the colon ADR 0024 keeps refusing. Each spelling
// is refused with ARTIFACT_PATH_INVALID by the path validator and by the state
// declaration check that calls it, instead of being cleaned into acceptance.
func TestADR0023ArtifactPathRejections(t *testing.T) {
	cases := []struct{ clause, path string }{
		{"outside the reserved prefix", "elsewhere/result.md"},
		{"absolute", "/.weft/artifacts/result.md"},
		{"absolute outside", "/etc/passwd"},
		{"network", "//host/.weft/artifacts/result.md"},
		{"drive", "C:/.weft/artifacts/result.md"},
		{"backslash", `.weft/artifacts/sub\result.md`},
		{"backslash prefix", `.weft\artifacts\result.md`},
		{"empty component", ".weft/artifacts//result.md"},
		{"trailing separator", ".weft/artifacts/result/"},
		{"prefix only", ".weft/artifacts/"},
		{"dot component", ".weft/artifacts/./result.md"},
		{"dot-dot component", ".weft/artifacts/../result.md"},
		{"dot-dot escape", ".weft/artifacts/sub/../../../escape"},
		{"trailing dot-dot", ".weft/artifacts/sub/.."},
		{"NUL", ".weft/artifacts/result\x00.md"},
		{"colon (ADR 0024)", ".weft/artifacts/result.md:stream"},
		{"expansion $", ".weft/artifacts/$HOME.md"},
		{"expansion ~", ".weft/artifacts/~user.md"},
		{"expansion *", ".weft/artifacts/*.md"},
		{"expansion ?", ".weft/artifacts/result?.md"},
		{"expansion [", ".weft/artifacts/result[1.md"},
		{"expansion ]", ".weft/artifacts/result1].md"},
		{"expansion {", ".weft/artifacts/result{a.md"},
		{"expansion }", ".weft/artifacts/resulta}.md"},
	}
	for _, tc := range cases {
		t.Run(tc.clause, func(t *testing.T) {
			err := ValidateArtifactPath(tc.path)
			if err == nil || !strings.HasPrefix(err.Error(), "ARTIFACT_PATH_INVALID: ") {
				t.Fatalf("path %q: want ARTIFACT_PATH_INVALID, got %v", tc.path, err)
			}
			state := State{Name: "alpha", ExecutorAction: "compose", Outputs: []OutputArtifact{{Name: "result", Path: tc.path}}, ArtifactHook: &ArtifactHook{Version: 1, Handler: "opaque"}}
			err = ValidateArtifacts(state)
			if err == nil || !strings.HasPrefix(err.Error(), "ARTIFACT_PATH_INVALID: ") {
				t.Fatalf("declaration with path %q: want ARTIFACT_PATH_INVALID, got %v", tc.path, err)
			}
		})
	}
	// Controls: the validator is not refusing everything, and the fixture
	// declaration is otherwise valid.
	for _, path := range []string{".weft/artifacts/result.md", ".weft/artifacts/sub/dir/result-1_final.v2.md", ".weft/artifacts/..hidden", ".weft/artifacts/a.b"} {
		if err := ValidateArtifactPath(path); err != nil {
			t.Fatalf("canonical path %q refused: %v", path, err)
		}
		state := State{Name: "alpha", ExecutorAction: "compose", Outputs: []OutputArtifact{{Name: "result", Path: path}}, ArtifactHook: &ArtifactHook{Version: 1, Handler: "opaque"}}
		if err := ValidateArtifacts(state); err != nil {
			t.Fatalf("declaration with canonical path %q refused: %v", path, err)
		}
	}
}
