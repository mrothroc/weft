package skillmetadata

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONRewritesOnlyDescriptionLiteral(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n", ""} {
		root := t.TempDir()
		fixtureFile(t, root, "skills/a.md", "---\ndescription: 'Monitoring & Alerting -> Green <ready> \"yes\"'\n---\nbody\n")
		input := "{\n  \"name\": \"fixture\", \"version\": \"1\",\n  \"description\": \"keep & >\",\n  \"bundle\": {\"skills\": [{\"id\": \"a\", \"title\": \"界\", \"path\": \"skills/a.md\",\n    \"description\" : \"stale \\\"value\\\"\", \"tags\": [\"first\", \"second\"]}]},\n  \"components\": {\"unknown\": true}\n}\n"
		input = strings.ReplaceAll(input, "\n", newline)
		result, err := PrepareManifest(filepath.Join(root, "plugin.json"), []byte(input))
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Replace(input, `"stale \"value\""`, `"Monitoring & Alerting -> Green <ready> \"yes\""`, 1)
		if string(result.Data) != want {
			t.Errorf("non-description bytes changed:\n%s\nwant:\n%s", result.Data, want)
		}
		assertNoHTMLEscapes(t, result.Data)
	}
}

func TestYAMLRewritesOnlyDescriptionValue(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		root := t.TempDir()
		fixtureFile(t, root, "skills/a.md", "---\ndescription: 'Monitoring & Alerting -> Green <ready>'\n---\nbody\n")
		prefix := "name: fixture\nbundle:\n  skills:\n    - id: a\n      path: skills/a.md\n      title: 'keep layout'\n      description: "
		old := ">- # keep comment\n        stale\n        trigger\n"
		suffix := "\n      tags: [one, two] # keep\n  components: {}\n"
		input := strings.ReplaceAll(prefix+old+suffix, "\n", newline)
		result, err := PrepareManifest(filepath.Join(root, "plugin.yaml"), []byte(input))
		if err != nil {
			t.Fatal(err)
		}
		want := strings.ReplaceAll(strings.Replace(prefix, "  skills:", "  "+generatedNotice+"\n  skills:", 1)+">- # keep comment\n        Monitoring & Alerting -> Green <ready>\n"+suffix, "\n", newline)
		if string(result.Data) != want {
			t.Errorf("non-description bytes changed:\n%s\nwant:\n%s", result.Data, want)
		}
		assertNoHTMLEscapes(t, result.Data)
	}
}

func TestYAMLDescriptionRoundTripsExactWhitespace(t *testing.T) {
	for _, value := range []string{"one  two", " leading ", "one\ntwo\n", "tabs\there", "control\x00value", strings.Repeat("word ", 40) + "last"} {
		root := t.TempDir()
		// Literal JSON strings are also valid YAML frontmatter scalars.
		source := "---\ndescription: " + literalForTest(value) + "\n---\nbody\n"
		fixtureFile(t, root, "skills/a.md", source)
		result, err := PrepareManifest(filepath.Join(root, "plugin.yaml"), []byte(testManifest))
		if err != nil {
			t.Fatal(err)
		}
		next, err := PrepareManifest(result.Path, result.Data)
		if err != nil || next.Skills[0].Actual != value || !bytes.Equal(next.Data, result.Data) {
			t.Fatalf("value=%q output=%s err=%v", value, result.Data, err)
		}
	}
}

func assertNoHTMLEscapes(t *testing.T, data []byte) {
	t.Helper()
	for _, escape := range []string{`\u0026`, `\u003c`, `\u003e`} {
		if bytes.Contains(bytes.ToLower(data), []byte(escape)) {
			t.Errorf("HTML escape %s in %s", escape, data)
		}
	}
}

func literalForTest(value string) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}
