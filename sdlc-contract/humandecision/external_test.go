package humandecision_test

import (
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestExternalModuleConformance(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"go.mod", "adapter_test.go"} {
		data, err := os.ReadFile(filepath.Join("testdata", "externalmodule", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		if name == "go.mod" {
			data = []byte(strings.Replace(string(data), "{{ROOT}}", strconv.Quote(filepath.ToSlash(root)), 1))
		} else if formatted, err := format.Source(data); err != nil || string(formatted) != string(data) {
			t.Fatalf("external fixture needs formatting: %v", err)
		}
		// #nosec G703 -- dir is this test's t.TempDir() and name is one of the fixed fixture names above.
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(broken string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "BROKEN_CASE="+broken)
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	deps, err := run("", "list", "-deps", "-test", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	if err != nil {
		t.Fatalf("%v: %s", err, deps)
	}
	const contract = "wefthq.dev/weft/sdlc-contract/humandecision"
	if !strings.Contains(deps, contract) {
		t.Fatal("missing contract dependency")
	}
	for _, line := range strings.Split(deps, "\n") {
		if line != "" && line != contract && !strings.HasPrefix(line, "example.org/decision-provider") {
			t.Fatalf("unexpected external dependency %q", line)
		}
	}
	args := []string{"test", "-count=1", "-v", "."}
	out, err := run("", args...)
	if err != nil || strings.Count(out, "--- PASS: TestProvider/") != 16 {
		t.Fatalf("external conformance: %v\n%s", err, out)
	}
	out, err = run("wait-answer", args...)
	if err == nil || !strings.Contains(out, "--- FAIL: TestProvider/wait-answer ") || !strings.Contains(out, "wait-answer: observed") {
		t.Fatalf("broken adapter did not fail the selected case: %v\n%s", err, out)
	}
}
