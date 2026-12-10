package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

func TestWeftLocalToolVocabulary(t *testing.T) {
	root := repoRoot(t)
	for _, tc := range []struct {
		path    string
		shipped bool
	}{
		{"plugins/weft-local/schemas/full", false},
		{"plugins/weft-local/schemas", true},
		{"internal/plugin/bundled/staged/weft-local/schemas", true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			path := filepath.Join(root, tc.path)
			if err := toolvocab.CheckSchemas(toolvocab.Local, os.DirFS(path), tc.shipped); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(path, "tasks.json"))
			if err != nil {
				t.Fatal(err)
			}
			fields, err := toolvocab.UpdateFieldsFromSchema(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := toolvocab.CheckUpdateFields(toolvocab.Local, fields); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type readCapture struct {
	toolvocab.TaskReads
	TaskID   string `json:"task_id"`
	Name     string `json:"name"`
	Claimant string `json:"claimant"`
}

func TestProviderTaskReadParity(t *testing.T) {
	local, hosted := os.Getenv("WEFT_LOCAL_TASK_READ_CAPTURE"), os.Getenv("WEFT_HOSTED_TASK_READ_CAPTURE")
	if local == "" && hosted == "" {
		t.Skip("supply real provider captures with the verification script")
	}
	left := readObservedTask(t, toolvocab.Local, local)
	right := readObservedTask(t, toolvocab.Hosted, hosted)
	if err := toolvocab.CompareTaskReads(left, right); err != nil {
		t.Fatal(err)
	}
}

func readObservedTask(t *testing.T, provider toolvocab.Provider, path string) toolvocab.ReadKeys {
	t.Helper()
	raw, err := os.ReadFile(path) // #nosec G703 -- Read-only capture path supplied by the verification harness.
	if err != nil {
		t.Fatal(err)
	}
	var capture readCapture
	if err := json.Unmarshal(raw, &capture); err != nil {
		t.Fatal(err)
	}
	keys, err := toolvocab.ObserveTaskReads(provider, capture.TaskReads, capture.TaskID, capture.Name, capture.Claimant)
	inventory, marshalErr := json.Marshal(keys)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	t.Logf("%s: %s", provider, inventory)
	if err != nil {
		t.Error(err)
	}
	return keys
}

func TestProviderUpdateFieldParity(t *testing.T) {
	local, hosted := os.Getenv("WEFT_LOCAL_UPDATE_FIELD_INVENTORY"), os.Getenv("WEFT_HOSTED_UPDATE_FIELD_INVENTORY")
	if local == "" && hosted == "" {
		t.Skip("supply source-derived inventories with the verification script")
	}
	left := readUpdateFieldInventory(t, toolvocab.Local, local)
	right := readUpdateFieldInventory(t, toolvocab.Hosted, hosted)
	if err := toolvocab.CompareUpdateFields(left, right); err != nil {
		t.Fatal(err)
	}
}

func readUpdateFieldInventory(t *testing.T, provider toolvocab.Provider, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path) // #nosec G703 -- Read-only inventory path supplied by the verification harness.
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string][]string
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s", provider, raw)
	return fields
}

func TestHostedToolVocabulary(t *testing.T) {
	root := os.Getenv("WEFT_HOSTED_TOOL_SCHEMAS")
	if root == "" {
		t.Skip("supply the hosted provider's shipping schemas")
	}
	if err := toolvocab.CheckSchemas(toolvocab.Hosted, os.DirFS(root), true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "tasks.schema.json")) // #nosec G703 -- Read the fixed schema under the operator-selected test directory.
	if err != nil {
		t.Fatal(err)
	}
	fields, err := toolvocab.UpdateFieldsFromSchema(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolvocab.CheckUpdateFields(toolvocab.Hosted, fields); err != nil {
		t.Fatal(err)
	}
}
