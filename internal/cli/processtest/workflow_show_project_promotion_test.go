//go:build unix

package processtest

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// The documented path to a tier-1 .weft/process.yaml is `weft workflow show
// --project`: its output loads at tier 1, takes verification.commands, and
// drives the verification gate. Plain `show` output carries full gate bodies
// that tier-1 loading refuses, which is why the help points at --project.
func TestWorkflowShowProjectPromotesToProcessYAML(t *testing.T) {
	host := filepath.Join(cliartifact.RepositoryPath("."), "weft")
	cache := t.TempDir()
	run := func(t *testing.T, root string, args ...string) (string, string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, host, args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "WEFT_BUNDLED_PLUGIN_CACHE="+cache)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	project := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		if _, stderr, err := run(t, root, "init"); err != nil {
			t.Fatalf("weft init: %v\n%s", err, stderr)
		}
		return root
	}
	promote := func(t *testing.T, root string, showArgs []string, command string) {
		t.Helper()
		out, stderr, err := run(t, root, append([]string{"workflow", "show"}, showArgs...)...)
		if err != nil {
			t.Fatalf("weft workflow show %v: %v\n%s", showArgs, err, stderr)
		}
		process := out + "verification:\n  commands: [[sh, -c, " + command + "]]\n"
		mustAuthWrite(t, filepath.Join(root, ".weft", "process.yaml"), process)
	}
	type gateResult struct {
		Code   string `json:"code"`
		Passed *bool  `json:"passed"`
		Result struct {
			Reason string `json:"reason"`
		} `json:"result"`
	}
	gate := func(t *testing.T, root string) (gateResult, string, error) {
		t.Helper()
		out, stderr, err := run(t, root, "gate", "run", "verification", "--evidence", "{}")
		var result gateResult
		if out != "" {
			if decodeErr := json.Unmarshal([]byte(out), &result); decodeErr != nil {
				t.Fatalf("gate output is not one JSON object: %v\n%s", decodeErr, out)
			}
		}
		return result, stderr, err
	}

	t.Run("project output passes", func(t *testing.T) {
		root := project(t)
		promote(t, root, []string{"--project"}, `"exit 0"`)
		result, stderr, err := gate(t, root)
		if err != nil || result.Code != "GATE_PASSED" || result.Passed == nil || !*result.Passed ||
			result.Result.Reason != "Declared verification commands passed" {
			t.Fatalf("verification gate = %+v, err %v\n%s", result, err, stderr)
		}
	})

	// Control: the declared command is what the gate ran.
	t.Run("project output runs the declared command", func(t *testing.T) {
		root := project(t)
		promote(t, root, []string{"--project"}, `"exit 3"`)
		result, stderr, err := gate(t, root)
		if result.Code == "GATE_PASSED" || result.Passed != nil && *result.Passed {
			t.Fatalf("a failing declared command passed: %+v, err %v\n%s", result, err, stderr)
		}
	})

	// Control: plain show output is the path the guidance steers away from.
	t.Run("plain output is refused at tier 1", func(t *testing.T) {
		root := project(t)
		promote(t, root, nil, `"exit 0"`)
		_, stderr, err := run(t, root, "workflow", "show")
		if err == nil || !strings.Contains(stderr, "unsupported declarative configuration") {
			t.Fatalf("plain show output loaded at tier 1: err %v\n%s", err, stderr)
		}
	})
}
