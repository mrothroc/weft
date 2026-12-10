package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func copyMismatch(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata/mismatch")); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestMismatchFixtureFailsAndGenerationRepairs(t *testing.T) {
	root := copyMismatch(t)
	var out bytes.Buffer
	if rc := run([]string{"--check", "--root", root}, &out); rc != 1 {
		t.Fatalf("rc=%d: %s", rc, out.String())
	}
	for _, required := range []string{"fixture/example", "skills/example.md", "plugin.yaml", "stale trigger", "canonical trigger"} {
		if !strings.Contains(out.String(), required) {
			t.Errorf("missing %q: %s", required, out.String())
		}
	}
	t.Logf("negative control: %s", out.String())
	if rc := run([]string{"--write", "--root", root}, &out); rc != 0 {
		t.Fatalf("generation rc=%d: %s", rc, out.String())
	}
	out.Reset()
	if rc := run([]string{"--check", "--root", root}, &out); rc != 0 {
		t.Fatalf("positive rc=%d: %s", rc, out.String())
	}
	t.Logf("positive control: %s", out.String())
}

func TestMakeTargetUsesCheckerAndRegistersOutputs(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	makefile := string(data)
	// The selftest is a callable target, not a gate: make test already runs this
	// package, so the gate list carries only verify-skill-descriptions.
	for _, token := range []string{"generate-skill-descriptions: generate-gate-inventory", "'plugins/*/plugin.yaml'", "'plugins/*/plugin.json'", "\tverify-skill-descriptions \\", "\nverify-skill-descriptions-selftest:", "\tgenerate-skill-descriptions \\"} {
		if !strings.Contains(makefile, token) {
			t.Errorf("missing registration %q", token)
		}
	}
	tool := filepath.Join(t.TempDir(), "checker")
	cmd := exec.Command("go", "build", "-o", tool, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	root := copyMismatch(t)
	path := filepath.Join(root, "plugins", "fixture", "plugin.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, arm := range []struct {
		name     string
		wantFail bool
	}{{"negative", true}, {"positive", false}} {
		if !arm.wantFail {
			if rc := run([]string{"--write", "--root", root}, &bytes.Buffer{}); rc != 0 {
				t.Fatal("generation failed")
			}
		}
		cmd := exec.Command("make", "--no-print-directory", "-f", filepath.Join(repo, "Makefile"), "verify-skill-descriptions", "SKILL_DESCRIPTION_ROOT="+root, "SKILL_DESCRIPTION_BIN="+tool)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if (err != nil) != arm.wantFail {
			t.Fatalf("%s: err=%v output=%s", arm.name, err, out)
		}
		if arm.wantFail {
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("target repaired fixture")
			}
			if !bytes.Contains(out, []byte("fixture/example")) {
				t.Fatalf("target lacked refusal: %s", out)
			}
		}
		t.Logf("make target %s: %s", arm.name, out)
	}
}

func TestOperationalFailureHasDistinctExit(t *testing.T) {
	var out bytes.Buffer
	if rc := run([]string{"--check", "--root", filepath.Join(t.TempDir(), "missing")}, &out); rc != 2 {
		t.Fatalf("rc=%d output=%s", rc, out.String())
	}
}

func TestJSONOnlyMismatchFailsAndGenerationRepairs(t *testing.T) {
	root := copyMismatch(t)
	path := filepath.Join(root, "plugins", "fixture", "plugin.yaml")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(filepath.Dir(path), "plugin.json")
	input := []byte(`{"name":"fixture","bundle":{"skills":[{"id":"example","path":"skills/example.md","description":"stale trigger"}]}}`)
	if err := os.WriteFile(path, input, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if rc := run([]string{"--check", "--root", root}, &out); rc != 1 {
		t.Fatalf("rc=%d: %s", rc, out.String())
	}
	if !strings.Contains(out.String(), "plugin.json") {
		t.Fatal(out.String())
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(input, after) {
		t.Fatal("check mutated JSON")
	}
	if rc := run([]string{"--write", "--root", root}, &out); rc != 0 {
		t.Fatalf("rc=%d: %s", rc, out.String())
	}
	if rc := run([]string{"--check", "--root", root}, &out); rc != 0 {
		t.Fatalf("rc=%d: %s", rc, out.String())
	}
}

func TestStagedOnlyMismatchFailsReadOnlyCheck(t *testing.T) {
	root := copyMismatch(t)
	var out bytes.Buffer
	if rc := run([]string{"--write", "--root", root}, &out); rc != 0 {
		t.Fatal(out.String())
	}
	staged := filepath.Join(root, "internal", "plugin", "bundled", "staged", "fixture")
	if err := os.MkdirAll(filepath.Join(staged, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	destination, err := os.OpenRoot(staged)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = destination.Close() })
	for _, rel := range []string{"plugin.yaml", "skills/example.md"} {
		data, err := os.ReadFile(filepath.Join(root, "plugins", "fixture", rel))
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.ReplaceAll(data, []byte("canonical trigger"), []byte("staged stale trigger"))
		f, err := destination.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if rc := run([]string{"--check", "--root", root}, &out); rc != 1 {
		t.Fatalf("rc=%d: %s", rc, out.String())
	}
	if strings.Count(out.String(), "skill description mismatch:") != 2 {
		t.Fatal(out.String())
	}
	t.Logf("staged negative control: %s", out.String())
}
