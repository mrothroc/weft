package process

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestArtifactDeclaration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	base := "process: {name: opaque}\ninitial: alpha\nstates:\n - name: alpha\n   executor_action: compose\n"
	for _, block := range []string{
		"   outputs: [{name: result, path: ../escape}]\n   artifact_hook: {version: 1, handler: opaque}\n",
		"   outputs: [{name: result, path: .weft/artifacts/result.md}]\n",
		"   outputs: null\n",
		"   outputs: [{name: result, path: .weft/artifacts/result.md, typo: true}]\n   artifact_hook: {version: 1, handler: opaque}\n",
	} {
		if _, err := ParseProcessYAML([]byte(base + block)); err == nil {
			t.Errorf("accepted invalid artifact declaration: %s", strings.TrimSpace(block))
		}
	}
}

func TestStateNullFieldDiagnostic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, key := range []string{"outputs", "artifact_hook", "execution"} {
		t.Run(key, func(t *testing.T) {
			var state State
			err := yaml.Unmarshal([]byte("name: alpha\n"+key+": null\n"), &state)
			want := key + " must not be null"
			if err == nil || err.Error() != want {
				t.Fatalf("want %q, got %v", want, err)
			}
		})
	}
}
