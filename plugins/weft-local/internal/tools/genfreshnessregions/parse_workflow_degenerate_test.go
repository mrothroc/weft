package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// degenerateWorkflowCases are the YAML documents that are syntactically valid
// but carry no workflow mapping. Before the root guard was added each of these
// PANICKED on root.Content[0] (an index out of range on a document node with no
// children) instead of failing loudly, which is exactly the shape the release
// review's finding 9 named. A generator must fail loudly on a degenerate result,
// so each case must return an ERROR mentioning what was wrong.
var degenerateWorkflowCases = []struct {
	name     string
	yaml     string
	wantWord string // a word the error must contain so the message names the fault
}{
	{"empty_document", "", "empty"},
	{"whitespace_only", "\n\n  \n", "empty"},
	{"comment_only", "# just a comment\n", "empty"},
	{"scalar_root", "just a scalar\n", "mapping"},
	{"sequence_root", "- a\n- b\n", "mapping"},
	{"null_root", "null\n", "mapping"},
}

// TestParseCIWorkflow_DegenerateYAMLFailsLoud is the finding-9 regression for
// the ci.yml reader: every degenerate document must come back as an error, and
// the error must name the fault. It must NOT panic.
func TestParseCIWorkflow_DegenerateYAMLFailsLoud(t *testing.T) {
	for _, tc := range degenerateWorkflowCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "ci.yml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0644); err != nil {
				t.Fatal(err)
			}

			_, _, err := parseCIWorkflow(path)
			if err == nil {
				t.Fatalf("parseCIWorkflow accepted a degenerate document (%q); want a loud error", tc.yaml)
			}
			if !strings.Contains(err.Error(), tc.wantWord) {
				t.Fatalf("error %q must name the fault (%q)", err.Error(), tc.wantWord)
			}
		})
	}
}

// TestParseReleaseWorkflow_DegenerateYAMLFailsLoud is the same regression for
// the release.yml reader, whose root index had the identical hole.
func TestParseReleaseWorkflow_DegenerateYAMLFailsLoud(t *testing.T) {
	for _, tc := range degenerateWorkflowCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "release.yml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0644); err != nil {
				t.Fatal(err)
			}

			_, err := parseReleaseWorkflow(path)
			if err == nil {
				t.Fatalf("parseReleaseWorkflow accepted a degenerate document (%q); want a loud error", tc.yaml)
			}
			if !strings.Contains(err.Error(), tc.wantWord) {
				t.Fatalf("error %q must name the fault (%q)", err.Error(), tc.wantWord)
			}
		})
	}
}

// TestParseCIWorkflow_MalformedYAMLFailsLoud pins that a document that does not
// even parse still returns an error rather than reaching the root index.
func TestParseCIWorkflow_MalformedYAMLFailsLoud(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.yml")
	if err := os.WriteFile(path, []byte("on: [unclosed\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, err := parseCIWorkflow(path)
	if err == nil {
		t.Fatal("parseCIWorkflow accepted malformed YAML; want a loud error")
	}
	if !strings.Contains(err.Error(), "parsing") {
		t.Fatalf("error %q should say it failed parsing", err.Error())
	}
}
