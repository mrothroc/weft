package skillmetadata

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureFile(t *testing.T, root, path, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPrepareManifestPreservesMetadataAndSource(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		t.Run(fmtNewline(newline), func(t *testing.T) {
			root := t.TempDir()
			source := "---\nname: a\ndescription: >-\n  canonical: trigger\n  with quotes \"yes\"\n---\n# Body\n"
			sp := fixtureFile(t, root, "skills/source.md", source)
			input := strings.ReplaceAll("name: fixture\nbundle:\n  # keep this comment\n  skills:\n    - id: a\n      path: skills/source.md\n      install_as: final\n      description: >-\n        stale\n        trigger\n      # keep trailing comment\n      tags: [one]\n      unknown: true\n  tools: []\n", "\n", newline)
			path := fixtureFile(t, root, "plugin.yaml", input)
			result, err := PrepareManifest(path, []byte(input))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Skills) != 1 || result.Skills[0].Expected != "canonical: trigger with quotes \"yes\"" {
				t.Fatalf("skills=%+v", result.Skills)
			}
			for _, retained := range []string{"  # keep this comment", "      # keep trailing comment", "      install_as: final", "      tags: [one]", "      unknown: true", "  tools: []"} {
				if !bytes.Contains(result.Data, []byte(retained+newline)) {
					t.Errorf("lost %q", retained)
				}
			}
			if err := WriteResult(result); err != nil {
				t.Fatal(err)
			}
			next, err := PrepareManifest(path, result.Data)
			if err != nil || !bytes.Equal(next.Data, result.Data) {
				t.Fatalf("unstable generation: %v", err)
			}
			actual, err := os.ReadFile(sp)
			if err != nil || string(actual) != source {
				t.Fatal("source changed")
			}
		})
	}
}

func fmtNewline(s string) string {
	if s == "\n" {
		return "LF"
	}
	return "CRLF"
}

func TestJSONGenerationPreservesUnknownFieldsAndMembership(t *testing.T) {
	root := t.TempDir()
	fixtureFile(t, root, "skills/a.md", "---\ndescription: canonical\n---\nbody\n")
	input := `{"name":"fixture","unknown":{"x":1},"bundle":{"skills":[{"id":"a","path":"skills/a.md","description":"stale","target_clients":["codex"],"unknown":true}],"tools":[]}}`
	path := fixtureFile(t, root, "plugin.json", input)
	result, err := PrepareManifest(path, []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Skills) != 1 || result.Skills[0].Expected != "canonical" {
		t.Fatalf("skills=%+v", result.Skills)
	}
	if err := WriteResult(result); err != nil {
		t.Fatal(err)
	}
	second, err := PrepareManifest(path, result.Data)
	if err != nil || !bytes.Equal(result.Data, second.Data) {
		t.Fatalf("unstable JSON: %v", err)
	}
	for _, key := range []string{`"unknown"`, `"target_clients"`, `"codex"`, `"tools"`} {
		if !bytes.Contains(result.Data, []byte(key)) {
			t.Errorf("lost %s", key)
		}
	}
}

func TestManifestPathsAreConfined(t *testing.T) {
	root := t.TempDir()
	outside := fixtureFile(t, t.TempDir(), "outside.md", "---\ndescription: outside\n---\n")
	if err := os.Symlink(outside, filepath.Join(root, "escape.md")); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"../outside.md", outside, "escape.md"} {
		input := "name: fixture\nbundle:\n  skills:\n    - id: a\n      path: " + source + "\n      description: stale\n"
		if _, err := PrepareManifest(filepath.Join(root, "plugin.yaml"), []byte(input)); err == nil {
			t.Errorf("accepted %q", source)
		}
	}
}

func TestMissingManifestDescriptionIsGenerated(t *testing.T) {
	root := t.TempDir()
	fixtureFile(t, root, "skills/a.md", testSource)
	input := "name: fixture\nbundle:\n  skills:\n    - id: a\n      path: skills/a.md\n      unknown: retained\n"
	path := fixtureFile(t, root, "plugin.yaml", input)
	result, err := PrepareManifest(path, []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	second, err := PrepareManifest(path, result.Data)
	if err != nil || len(second.Skills) != 1 || second.Skills[0].Actual != "canonical" || !bytes.Equal(second.Data, result.Data) {
		t.Fatalf("result=%s err=%v", result.Data, err)
	}
}

func TestUnsupportedManifestLayoutsRefuseWithoutWriting(t *testing.T) {
	root := t.TempDir()
	fixtureFile(t, root, "skills/a.md", testSource)
	for _, entry := range []string{
		"    - {id: a, path: skills/a.md, description: stale}\n",
		"    - id: a\n      path: skills/a.md\n      description: \"stale\n        trigger\"\n",
		"    - id: a\n      path: skills/a.md\n      description: stale\n        trigger\n",
		"    - id: a\n      path: skills/a.md\n      description: stale\n\n        trigger\n",
	} {
		input := "name: fixture\nbundle:\n  skills:\n" + entry
		path := fixtureFile(t, root, "plugin.yaml", input)
		if _, err := PrepareManifest(path, []byte(input)); err == nil {
			t.Errorf("accepted unsafe layout: %s", input)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != input {
			t.Fatal("refusal altered manifest")
		}
	}
}

func TestWriteResultRefusesConcurrentEdit(t *testing.T) {
	root := t.TempDir()
	fixtureFile(t, root, "skills/a.md", testSource)
	path := fixtureFile(t, root, "plugin.yaml", testManifest)
	result, err := PrepareManifest(path, []byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	changed := []byte(testManifest + "# another author\n")
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := WriteResult(result); err == nil {
		t.Fatal("overwrote concurrent edit")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(changed, after) {
		t.Fatal("concurrent edit lost")
	}
}
