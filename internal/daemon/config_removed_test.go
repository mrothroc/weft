package daemon

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Structural access keeps the first red run compilable before the typed error
// is introduced. Implementations must expose the same stable error facts.
type removedConfigError interface {
	error
	RemovedKey() string
	Replacement() string
	Reason() string
}

func checkRemovedConfig(t *testing.T, key string, values []string, replacements ...string) {
	t.Helper()
	for _, value := range values {
		t.Run(value, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, ".weft", "daemon.yaml")
			input := []byte(key + ": " + value + "\n")
			if err := os.WriteFile(path, input, 0600); err != nil {
				t.Fatal(err)
			}
			loaders := []func() error{
				func() error { _, err := LoadConfig(root); return err },
				func() error { _, err := LoadConfigFile(path, io.Discard); return err },
				func() error { _, err := EnableExecutors(path, []string{"codex"}); return err },
			}
			for i, load := range loaders {
				err := load()
				var removed removedConfigError
				if !errors.As(err, &removed) {
					t.Errorf("loader %d: %s was accepted or lacked typed removal: %v", i, key, err)
					continue
				}
				if removed.RemovedKey() != key || removed.Reason() != "daemon_config_key_removed" {
					t.Errorf("loader %d: wrong typed removal: %v", i, removed)
				}
				for _, replacement := range replacements {
					if !strings.Contains(removed.Replacement(), replacement) {
						t.Errorf("replacement %q missing %q", removed.Replacement(), replacement)
					}
				}
				if !strings.Contains(err.Error(), path) && i < 2 {
					t.Errorf("loader %d: source path missing: %v", i, err)
				}
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != string(input) {
				t.Fatalf("refused edit changed input: %q err=%v", got, err)
			}
		})
	}
}
func TestDaemonConfig_RejectRemovedGatedPipeline(t *testing.T) {
	checkRemovedConfig(t, "gated_pipeline", []string{"false", "true", "null"}, "workflow gates", "ADR 0020 §6")
}
func TestDaemonConfig_RejectRemovedGateNames(t *testing.T) {
	checkRemovedConfig(t, "gate_names", []string{"[]", "[inspect]", "null"}, "workflow gates", "ADR 0020 §6")
}
func TestDaemonConfig_RejectRemovedRevisionBudget(t *testing.T) {
	checkRemovedConfig(t, "revision_budget", []string{"0", "3", "null"}, "run's single revision budget")
}
func TestDaemonConfig_RejectRemovedProjectRoot(t *testing.T) {
	checkRemovedConfig(t, "project_root", []string{"''", "'/workspace'", "null"}, "runtime", "root")
}

func TestDaemonConfig_RemovedKeyDecodeControls(t *testing.T) {
	for _, input := range []string{
		"base: &old {gated_pipeline: false}\n<<: *old\n",
		"base: &old {gate_names: []}\n<<: [*old]\n",
		"revision_budget: 0\nrevision_budget: 1\n",
		"gated_pipeline: false\nproject_root: ''\n",
	} {
		t.Run(input, func(t *testing.T) {
			_, _, err := parseConfigData([]byte(input))
			var removed removedConfigError
			if !errors.As(err, &removed) {
				t.Fatalf("removed key bypassed typed validation: %v", err)
			}
		})
	}
	for _, input := range []string{"&cycle {<<: *cycle}", "[gated_pipeline]", "max_concurrent: 3\n---\ngated_pipeline: false\n"} {
		if _, _, err := parseConfigData([]byte(input)); err == nil {
			t.Errorf("malformed/root/multi-document config accepted: %q", input)
		}
	}
	input := []byte("max_concurrent: 7\nbase: &extra {gated_pipeline: false}\ncustom_extension: true\n")
	cfg, _, err := parseConfigData(input)
	if err != nil || cfg.MaxConcurrent != 7 {
		t.Fatalf("nested unrelated extension or capacity refused: cfg=%+v err=%v", cfg, err)
	}
	generated, err := generateDefaultYAML()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"gated_pipeline:", "gate_names:", "revision_budget:", "project_root:"} {
		if strings.Contains(generated, key) {
			t.Errorf("default still writes %s", key)
		}
	}
}
