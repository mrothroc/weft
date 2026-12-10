package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testDecisionOpenAPI = "components:\n  schemas:\n    CreateDecision:\n      properties:\n        title: {type: string}\n        source: {type: string}\n"
const testDecisionOverlay = "fields:\n  title: {from: title}\n  decided_by: {from: source, enum: [human, agent]}\nrequired: [title, decided_by]\n"

const testDecisionPolicy = "plugins/weft-local/internal/paramcontract/decision_recording.json"

func TestDecisionRecordingGeneration(t *testing.T) {
	// Compile the real generator with the policy file absent from the Go
	// package's source view, including the embed file list.
	dir := t.TempDir()
	policy, err := filepath.Abs("../../paramcontract/decision_recording.json")
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {policy: ""}})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "go-overlay.json", string(overlay))
	binary := filepath.Join(dir, "genparams")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-overlay", filepath.Join(dir, "go-overlay.json"), "-o", binary, ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build with policy absent: %v\n%s", err, output)
	}

	t.Run("bootstrap_and_deterministic", func(t *testing.T) {
		root := decisionFixture(t, testDecisionOpenAPI, testDecisionOverlay, "create", "decide")
		if err := runDecisionGenerator(t, binary, root); err != nil {
			t.Fatal(err)
		}
		first := decisionTree(t, root)
		wantPolicy := `{"required":["title","decided_by"],"enums":{"decided_by":["human","agent"]}}`
		assertDecisionJSON(t, first[testDecisionPolicy].body, wantPolicy)
		for _, tool := range []struct{ name, action string }{{"decisions", "create"}, {"knowledge", "decide"}} {
			full := first["plugins/weft-local/schemas/full/"+tool.name+".json"].body
			shipped := first["plugins/weft-local/schemas/"+tool.name+".json"].body
			wantBranch := fmt.Sprintf(`{"properties":{"action":{"const":%q},"title":{"type":"string"},"decided_by":{"type":"string","enum":["human","agent"]}},"required":["action","title","decided_by"]}`, tool.action)
			for _, data := range []string{full, shipped} {
				var schema struct{ OneOf []json.RawMessage }
				if err := json.Unmarshal([]byte(data), &schema); err != nil || len(schema.OneOf) != 2 {
					t.Fatalf("decode %s branches: %v (%s)", tool.name, err, data)
				}
				assertDecisionJSON(t, string(schema.OneOf[0]), wantBranch)
				assertDecisionJSON(t, string(schema.OneOf[1]), `{"properties":{"action":{"const":"get"}},"required":["action"]}`)
			}
		}
		if err := runDecisionGenerator(t, binary, root); err != nil {
			t.Fatal(err)
		}
		second := decisionTree(t, root)
		if len(first) != len(second) {
			t.Fatalf("file inventory changed on second run: %d versus %d files", len(first), len(second))
		}
		for path, previous := range first {
			if current, exists := second[path]; !exists || current.body != previous.body {
				t.Errorf("%s is not byte-stable", path)
			}
		}
	})

	for _, tc := range []struct {
		name, spec, overlay, create, decide, diagnostic string
	}{
		{"empty_spec", strings.ReplaceAll(testDecisionOpenAPI, "properties:\n        title: {type: string}\n        source: {type: string}", "properties: {}"), testDecisionOverlay, "create", "decide", "openapi.yaml: CreateDecision has no properties"},
		{"empty_overlay", testDecisionOpenAPI, "fields: {}\nrequired: [title]\n", "create", "decide", "decision-recording.overlay.yaml: no fields"},
		{"missing_mapping", testDecisionOpenAPI, strings.Replace(testDecisionOverlay, "from: source", "from: absent", 1), "create", "decide", `decided_by maps to missing neutral property "absent"`},
		{"undeclared_required", testDecisionOpenAPI, strings.Replace(testDecisionOverlay, "[title, decided_by]", "[title, unknown]", 1), "create", "decide", `required field "unknown" has no merged property`},
		{"empty_required", testDecisionOpenAPI, strings.Replace(testDecisionOverlay, "[title, decided_by]", "[]", 1), "create", "decide", "no required payload fields"},
		{"missing_target", testDecisionOpenAPI, testDecisionOverlay, "create", "record", "full/knowledge.json: found 0 branches for decide"},
		{"duplicate_create", testDecisionOpenAPI, testDecisionOverlay, "create,create", "decide", "full/decisions.json: found 2 branches for create"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := decisionFixture(t, tc.spec, tc.overlay, tc.create, tc.decide)
			writeFixture(t, root, testDecisionPolicy, "unchanged service output")
			writeFixture(t, root, "plugins/weft-local/schemas/decisions.json", "unchanged schema output")
			before := decisionTree(t, root)
			err := runDecisionGenerator(t, binary, root)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(string(exitErr.Stderr), tc.diagnostic) {
				t.Errorf("generator result: %v, want exit 1 and %q", err, tc.diagnostic)
			}
			if after := decisionTree(t, root); !reflect.DeepEqual(after, before) {
				t.Error("generator wrote files after rejecting its inputs")
			}
		})
	}
}

func decisionFixture(t *testing.T, spec, overlay, create, decide string) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "specs/resource/openapi.yaml", spec)
	writeFixture(t, root, "plugins/weft-local/schemas/decision-recording.overlay.yaml", overlay)
	for _, tool := range []struct{ name, actions string }{{"decisions", create}, {"knowledge", decide}} {
		var branches []string
		for _, action := range strings.Split(tool.actions, ",") {
			branches = append(branches, fmt.Sprintf(`{"properties":{"action":{"const":%q},"stale":{"type":"string"}},"required":["action","stale"]}`, action))
		}
		branches = append(branches, `{"properties":{"action":{"const":"get"}},"required":["action"]}`)
		writeFixture(t, root, "plugins/weft-local/schemas/full/"+tool.name+".json", `{"oneOf":[`+strings.Join(branches, ",")+`]}`)
	}
	writeFixture(t, root, "plugins/weft-local/internal/paramcontract/consumed.json", "{}")
	return root
}

func runDecisionGenerator(t *testing.T, binary, root string) error {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary)
	cmd.Dir = filepath.Join(root, "plugins/weft-local/schemas")
	_, err := cmd.Output()
	return err
}

func writeFixture(t *testing.T, root, name, data string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1234, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

type decisionFile struct {
	body string
	time time.Time
}

func decisionTree(t *testing.T, root string) map[string]decisionFile {
	t.Helper()
	files := map[string]decisionFile{}
	tree, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := tree.ReadFile(name)
		if err != nil {
			return err
		}
		files[name] = decisionFile{string(data), info.ModTime()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func assertDecisionJSON(t *testing.T, actual, want string) {
	t.Helper()
	var got, expected any
	if err := json.Unmarshal([]byte(actual), &got); err != nil {
		t.Fatalf("decode generated JSON: %v (%s)", err, actual)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("generated JSON = %s, want %s", actual, want)
	}
}
