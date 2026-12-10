package processtest

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func disabledCLI(t *testing.T, root string, args ...string) map[string]any {
	t.Helper()
	binary, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	argv := append([]string{"-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli"}, args...)
	cmd := exec.CommandContext(ctx, binary, argv...)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("CLI %v: %v\nstdout=%s\nstderr=%s", args, err, stdout.String(), stderr.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("CLI JSON: %v: %s", err, stdout.String())
	}
	return result
}

func disabledResultID(t *testing.T, result map[string]any) string {
	t.Helper()
	if id, ok := result["id"].(string); ok && id != "" {
		return id
	}
	for _, key := range []string{"project", "task", "data"} {
		if inner, ok := result[key].(map[string]any); ok {
			return disabledResultID(t, inner)
		}
	}
	t.Fatalf("response missing id: %v", result)
	return ""
}
