package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

const happyFixture = `{
  "oneOf": [
    {
      "properties": {
        "action": {
          "const": "list"
        },
        "limit": {
          "type": "integer",
          "description": "Maximum number of items to return (default 50, max 200)"
        },
        "offset": {
          "type": "number",
          "description": "Number of items to skip for pagination (default 0)"
        }
      },
      "required": [
        "action"
      ]
    },
    {
      "properties": {
        "action": {
          "const": "get"
        }
      }
    }
  ]
}
`

const multiActionFixture = `{
  "oneOf": [
    {
      "properties": {
        "action": {
          "const": "list"
        },
        "limit": {
          "type": "number",
          "description": "Maximum number of items to return (default 50, max 200)"
        },
        "offset": {
          "type": "number",
          "description": "Number of items to skip for pagination (default 0)"
        }
      },
      "required": [
        "action"
      ]
    },
    {
      "properties": {
        "action": {
          "const": "list_status_history"
        },
        "limit": {
          "type": "number",
          "description": "Maximum number of status transitions to return (default 50, max 200)"
        },
        "offset": {
          "type": "number",
          "description": "Number of status transitions to skip (default 0)",
          "minimum": 0
        }
      },
      "required": [
        "action"
      ]
    }
  ]
}
`

const missingListBranchFixture = `{
  "oneOf": [
    {
      "properties": {
        "action": {
          "const": "get"
        },
        "limit": {
          "type": "number"
        }
      }
    }
  ]
}
`

const missingLimitFixture = `{
  "oneOf": [
    {
      "properties": {
        "action": {
          "const": "list"
        },
        "offset": {
          "type": "number"
        }
      }
    }
  ]
}
`

// writeFixture writes content to a temp schema file and returns its path.
func writeFixture(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "releases.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return path
}

// listLimit returns the parsed limit property of the list branch.
func listLimit(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	var doc struct {
		OneOf []struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("result is not valid JSON: %v", err)
	}
	for _, branch := range doc.OneOf {
		action, _ := branch.Properties["action"]["const"].(string)
		if action == "list" {
			limit, ok := branch.Properties["limit"]
			if !ok {
				t.Fatalf("list branch has no limit property")
			}
			return limit
		}
	}
	t.Fatalf("result has no list branch")
	return nil
}

// branchProperty returns the parsed property of the named oneOf branch.
func branchProperty(t *testing.T, path string, action string, property string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	var doc struct {
		OneOf []struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("result is not valid JSON: %v", err)
	}
	for _, branch := range doc.OneOf {
		name, _ := branch.Properties["action"]["const"].(string)
		if name == action {
			prop, ok := branch.Properties[property]
			if !ok {
				t.Fatalf("%s branch has no %s property", action, property)
			}
			return prop
		}
	}
	t.Fatalf("result has no %s branch", action)
	return nil
}

// hasDuplicateKeysFixtureCases maps a JSON document to whether any object
// key appears twice. Values that merely repeat (string values, array
// elements, nested values) are NOT duplicate keys, and the same key in
// SIBLING objects is not a duplicate either.
var hasDuplicateKeysFixtureCases = []struct {
	name string
	raw  string
	want bool
}{
	{"repeated string VALUE in one object", `{"a":"x","b":"x"}`, false},
	{"repeated array ELEMENT", `{"a":["x","x"]}`, false},
	{"repeated nested VALUE", `{"o":{"a":"x"},"p":{"b":"x"}}`, false},
	{"repeated bare string across branches", `{"o":{"type":"object"},"p":{"type":"object"}}`, false},
	{"repeated top-level KEY", `{"a":1,"a":2}`, true},
	{"repeated nested KEY", `{"o":{"a":1,"a":2}}`, true},
	{"repeated key inside array object", `{"a":[{"k":1,"k":2}]}`, true},
	{"distinct keys are fine", `{"a":1,"b":2}`, false},
	{"duplicate key AFTER a nested object value", `{"a":{"b":1},"c":2,"c":3}`, true},
	{"duplicate key AFTER a nested array value", `{"a":[1],"c":2,"c":3}`, true},
	{"duplicate key after an empty nested object", `{"o":{},"a":1,"a":2}`, true},
	{"same key in SIBLING objects is not a duplicate", `{"a":[{"k":1},{"k":2}]}`, false},
	{"duplicate key after a deeply nested value", `{"a":{"b":{"c":1}},"d":1,"d":2}`, true},
	{"key equal to its own value", `{"a":"a"}`, false},
	{"key equal to a later sibling value", `{"a":"b","b":1}`, false},
	{"duplicate key separated by a nested value", `{"c":1,"a":{"b":1},"c":3}`, true},
}

// TestHasDuplicateKeysDistinguishesKeysFromValues pins the detector to
// structural key/value position. It calls the production hasDuplicateKeys on
// literal fixtures and compares against literal expectations: no test-side
// reimplementation of the scan exists, so the test cannot share a blind spot
// with the code it checks.
func TestHasDuplicateKeysDistinguishesKeysFromValues(t *testing.T) {
	for _, tc := range hasDuplicateKeysFixtureCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hasDuplicateKeys([]byte(tc.raw))
			if err != nil {
				t.Fatalf("hasDuplicateKeys(%s) returned error %v, want nil", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("hasDuplicateKeys(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

// hasDuplicateKeysErrorCases are documents the scan cannot evaluate. Each must
// surface an error: inability to evaluate something is not a clean result.
var hasDuplicateKeysErrorCases = []struct {
	name string
	raw  string
}{
	{"malformed JSON", `{"a":`},
	{"truncated JSON", `{"a":1`},
	{"trailing token after the single top-level value", `{"a":1} {"b":2}`},
	{"empty input", ``},
}

// TestHasDuplicateKeysErrorsWhenUnevaluable proves the scan never reports a
// clean "no duplicates" for a document it could not fully read. The old
// signature returned false on any decode error, so a malformed schema read as
// valid.
func TestHasDuplicateKeysErrorsWhenUnevaluable(t *testing.T) {
	for _, tc := range hasDuplicateKeysErrorCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := hasDuplicateKeys([]byte(tc.raw)); err == nil {
				t.Errorf("hasDuplicateKeys(%s) returned nil error, want an error", tc.raw)
			}
		})
	}
}

// TestHasDuplicateKeysScansTopLevelArray pins the hole the old generate guard
// left open: a top-level array cannot unmarshal into a map, so the previous
// `json.Unmarshal(result, &probe)` gate skipped the scan and a duplicate-key
// object inside the array was never reported.
func TestHasDuplicateKeysScansTopLevelArray(t *testing.T) {
	got, err := hasDuplicateKeys([]byte(`[{"a":1,"a":2}]`))
	if err != nil {
		t.Fatalf("hasDuplicateKeys(top-level array): %v", err)
	}
	if !got {
		t.Errorf("hasDuplicateKeys([{\"a\":1,\"a\":2}]) = false, want true")
	}
}

// assertNoDuplicateKeys fails when the file at path declares an object key
// more than once. It calls the production hasDuplicateKeys directly rather
// than reimplementing the scan, so it cannot share its blind spot.
func assertNoDuplicateKeys(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	dup, err := hasDuplicateKeys(raw)
	if err != nil {
		t.Fatalf("hasDuplicateKeys: %v\n%s", err, raw)
	}
	if dup {
		t.Errorf("result declares duplicate JSON keys:\n%s", raw)
	}
}

// assertDerivedPageSize asserts the rewritten page-size contract on one
// property: a digit-free description and declared numeric keywords. wantMax 0
// means the property declares no maximum (offset).
func assertDerivedPageSize(t *testing.T, prop map[string]any, wantDefault int, wantMax int) {
	t.Helper()
	desc, _ := prop["description"].(string)
	if desc == "" {
		t.Fatalf("description is empty")
	}
	if strings.ContainsAny(desc, "0123456789") {
		t.Errorf("description %q contains a digit; the constraint must be machine-readable, not prose", desc)
	}
	if got := prop["default"]; got != float64(wantDefault) {
		t.Errorf("default = %v, want %d", got, wantDefault)
	}
	if wantMax > 0 {
		if got := prop["maximum"]; got != float64(wantMax) {
			t.Errorf("maximum = %v, want %d", got, wantMax)
		}
	}
}

func TestGenerateHappyPath(t *testing.T) {
	path := writeFixture(t, happyFixture)
	if err := generate(path, []string{"list"}); err != nil {
		t.Fatalf("generate: %v", err)
	}

	limit := listLimit(t, path)
	if got := limit["type"]; got != "integer" {
		t.Errorf("type = %v, want integer", got)
	}
	if got := limit["minimum"]; got != float64(1) {
		t.Errorf("minimum = %v, want 1", got)
	}
	if got := limit["default"]; got != float64(mcp.DefaultLimit) {
		t.Errorf("default = %v, want %d", got, mcp.DefaultLimit)
	}
	if got := limit["maximum"]; got != float64(mcp.MaxLimit) {
		t.Errorf("maximum = %v, want %d", got, mcp.MaxLimit)
	}

	desc, _ := limit["description"].(string)
	if desc == "" {
		t.Fatalf("description is empty")
	}
	if strings.ContainsAny(desc, "0123456789") {
		t.Errorf("description %q contains a digit (AC3: numbers must not duplicate a declared constraint)", desc)
	}

	// The offset property is rewritten too: the page-size default is declared
	// as a keyword and the hand-copied prose is removed, so the host renderer
	// never prints the same constraint twice.
	offset := branchProperty(t, path, "list", "offset")
	if got := offset["type"]; got != "integer" {
		t.Errorf("offset type = %v, want integer", got)
	}
	assertDerivedPageSize(t, offset, 0, 0)
	if got := offset["minimum"]; got != float64(0) {
		t.Errorf("offset minimum = %v, want 0", got)
	}

	// Key order must survive the splice.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	if bytes.Index(raw, []byte(`"limit"`)) > bytes.Index(raw, []byte(`"offset"`)) {
		t.Errorf("limit property moved after offset; the splice must preserve position")
	}
	assertNoDuplicateKeys(t, path)
}

// TestGeneratePerActionLimits proves one file can carry several paginating
// actions that share the same parsePagination clamp (list and
// list_status_history), and that each branch is rewritten in place.
func TestGeneratePerActionLimits(t *testing.T) {
	path := writeFixture(t, multiActionFixture)
	if err := generate(path, []string{"list", "list_status_history"}); err != nil {
		t.Fatalf("generate: %v", err)
	}

	for _, action := range []string{"list", "list_status_history"} {
		limit := branchProperty(t, path, action, "limit")
		if got := limit["type"]; got != "integer" {
			t.Errorf("%s limit type = %v, want integer", action, got)
		}
		if got := limit["minimum"]; got != float64(1) {
			t.Errorf("%s limit minimum = %v, want 1", action, got)
		}
		assertDerivedPageSize(t, limit, mcp.DefaultLimit, mcp.MaxLimit)

		offset := branchProperty(t, path, action, "offset")
		if got := offset["type"]; got != "integer" {
			t.Errorf("%s offset type = %v, want integer", action, got)
		}
		assertDerivedPageSize(t, offset, 0, 0)
		if got := offset["minimum"]; got != float64(0) {
			t.Errorf("%s offset minimum = %v, want 0", action, got)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"const": "list_status_history"`)) {
		t.Errorf("second action branch was lost:\n%s", raw)
	}
	assertNoDuplicateKeys(t, path)
}

// TestGeneratePreservesAuthorProse proves the generator only removes the
// hand-copied numeric parenthetical: action-specific description prose (for
// example the status-history wording) must survive, because it is the only
// human-facing edit-flag help the surface has.
func TestGeneratePreservesAuthorProse(t *testing.T) {
	path := writeFixture(t, multiActionFixture)
	if err := generate(path, []string{"list", "list_status_history"}); err != nil {
		t.Fatalf("generate: %v", err)
	}

	want := map[string]string{
		"list":                "Maximum number of items to return",
		"list_status_history": "Maximum number of status transitions to return",
	}
	for action, wantDesc := range want {
		if got := branchProperty(t, path, action, "limit")["description"]; got != wantDesc {
			t.Errorf("%s limit description = %q, want %q", action, got, wantDesc)
		}
	}
	if got := branchProperty(t, path, "list_status_history", "offset")["description"]; got != "Number of status transitions to skip" {
		t.Errorf("list_status_history offset description = %q, want the author's prose with the parenthetical removed", got)
	}
}

// misspelled action: a requested action with zero branch markers must be an
// error, never a silent no-op, and the file must be left byte-identical.
func TestGenerateRequestedActionAbsent(t *testing.T) {
	path := writeFixture(t, missingListBranchFixture)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	err = generate(path, []string{"list"})
	if err == nil {
		t.Fatalf("generate succeeded for an absent action; want an error")
	}
	if !strings.Contains(err.Error(), "list") {
		t.Errorf("error = %q, want it to name the absent action", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("file was modified on a failed extraction:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestGenerateSecondActionAbsent proves a multi-action request is all-or-nothing
// for the reported action: the missing action is named and the file is untouched
// even though an earlier action in the same request was present.
func TestGenerateSecondActionAbsent(t *testing.T) {
	path := writeFixture(t, happyFixture)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	err = generate(path, []string{"list_status_history"})
	if err == nil {
		t.Fatalf("generate succeeded for an absent action; want an error")
	}
	if !strings.Contains(err.Error(), "list_status_history") {
		t.Errorf("error = %q, want it to name the absent action", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("file was modified on a failed extraction")
	}
}

func TestGenerateDegenerate(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "missing list branch", content: missingListBranchFixture, wantErr: "must match exactly one branch"},
		{name: "missing limit property", content: missingLimitFixture, wantErr: "no \"limit\": {"},
		{name: "invalid json", content: "{\n  \"oneOf\": [ oops\n}\n", wantErr: "not valid JSON"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := writeFixture(t, tc.content)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}

			err = generate(path, []string{"list"})
			if err == nil {
				t.Fatalf("generate succeeded on degenerate input; want an error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantErr)
			}

			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read after: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("file was modified on a failed extraction:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestGenerateMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.json")
	if err := generate(path, []string{"list"}); err == nil {
		t.Fatalf("generate succeeded on a missing file; want an error")
	}
}

// TestValidateRewriteFailsLoudly proves the post-rewrite guard cannot pass a
// result it could not evaluate. The previous shape was `if json.Valid(result)
// {...}` around the duplicate scan, so invalid bytes skipped the check
// entirely and were written while generate reported success.
func TestValidateRewriteFailsLoudly(t *testing.T) {
	tests := []struct {
		name    string
		result  string
		wantErr string
	}{
		{"invalid JSON is refused", `{"oneOf": [oops}`, "invalid JSON"},
		{"truncated JSON is refused", `{"a":1`, "invalid JSON"},
		// json.Valid already rejects a second top-level value, so this is
		// caught by the invalid-JSON gate; the point is that it is refused, not
		// that a particular branch refuses it.
		{"trailing token is refused", `{"a":1} {"b":2}`, "invalid JSON"},
		{"duplicate keys are refused", `{"a":1,"a":2}`, "duplicate JSON keys"},
		{"top-level array with a duplicate is refused", `[{"a":1,"a":2}]`, "duplicate JSON keys"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRewrite("schemas/full/probe.json", []byte(tc.result))
			if err == nil {
				t.Fatalf("validateRewrite(%s) returned nil; want an error", tc.result)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), "schemas/full/probe.json") {
				t.Errorf("error = %q, want it to name the path", err)
			}
		})
	}

	t.Run("a clean rewrite is accepted", func(t *testing.T) {
		if err := validateRewrite("schemas/full/probe.json", []byte(`{"a":1,"b":2}`)); err != nil {
			t.Errorf("validateRewrite(clean) = %v, want nil", err)
		}
	})
}
