package main

import (
	"bytes"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

func TestGenerateLineEndings(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		t.Run(newline, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "plugin.yaml")
			prefix := "bundle:" + newline
			suffix := "  # END generated executable gate inventory" + newline + "  docs: []" + newline
			input := prefix + "  # BEGIN generated executable gate inventory" + newline + "  gates: []" + newline + suffix
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			if err := generate(path, ""); err != nil {
				t.Fatal(err)
			}
			first, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(first, []byte(prefix)) || !bytes.HasSuffix(first, []byte(suffix)) || !bytes.Contains(first, []byte("    - name: verification"+newline)) {
				t.Fatalf("unexpected output: %q", first)
			}
			if !bytes.Contains(first, []byte("      evidence_help:")) {
				t.Fatal("generated gate declarations lack evidence_help")
			}
			var decoded struct {
				Bundle struct {
					Gates []struct {
						Name         string `yaml:"name"`
						EvidenceHelp string `yaml:"evidence_help"`
					} `yaml:"gates"`
				} `yaml:"bundle"`
			}
			if err := yaml.Unmarshal(first, &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.Bundle.Gates) != len(gatecatalog.Entries) {
				t.Fatalf("gate count=%d", len(decoded.Bundle.Gates))
			}
			for i, entry := range gatecatalog.Entries {
				got := decoded.Bundle.Gates[i]
				if got.Name != entry.Name || got.EvidenceHelp != entry.EvidenceHelp {
					t.Fatalf("round trip: %+v != %+v", got, entry)
				}
			}
			if newline == "\r\n" && bytes.Contains(bytes.ReplaceAll(first, []byte("\r\n"), nil), []byte("\n")) {
				t.Fatal("mixed line endings")
			}
			if err := generate(path, ""); err != nil {
				t.Fatal(err)
			}
			second, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(first, second) {
				t.Fatal("generation is not stable")
			}
		})
	}
}

func TestGenerateSkillDescriptions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "plugin.yaml")
	source := []byte("---\ndescription: canonical trigger\n---\n# Untouched body\n")
	if err := os.WriteFile(filepath.Join(dir, "skill.md"), source, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := "name: fixture\nbundle:\n  # BEGIN generated executable gate inventory\n  gates: []\n  # END generated executable gate inventory\n  skills:\n    - id: example\n      path: skill.md\n      description: stale trigger\n"
	if err := os.WriteFile(path, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := generate(path, ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("description: >-\n        canonical trigger\n")) {
		t.Fatalf("description not derived: %s", data)
	}
	after, err := os.ReadFile(filepath.Join(dir, "skill.md"))
	if err != nil || !bytes.Equal(source, after) {
		t.Fatal("generator changed source body")
	}
}

func TestGenerateWorkerContextDeclarations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugin.yaml")
	input := "bundle:\n  # BEGIN generated executable gate inventory\n  gates: []\n  # END generated executable gate inventory\n"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	if err := generate(path, ""); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Bundle struct {
			Gates []struct {
				Name          string
				WorkerContext *struct {
					Conditional bool `yaml:"binding_validation"`
					Supported   *bool
					Reason      string
				} `yaml:"worker_context"`
			}
		}
	}
	if err := yaml.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for i, entry := range decoded.Bundle.Gates {
		if entry.WorkerContext == nil || entry.WorkerContext.Supported == nil {
			t.Errorf("generated gate %s lacks explicit worker_context", entry.Name)
			continue
		}
		want := gatecatalog.Entries[i].WorkerContext
		if entry.WorkerContext.Conditional != (entry.Name == gatecatalog.ScriptRunner) || *entry.WorkerContext.Supported != want.Supported || entry.WorkerContext.Reason != want.Reason {
			t.Errorf("worker context round trip for %s: got=%+v want=%+v", entry.Name, entry.WorkerContext, want)
		}
	}
}
