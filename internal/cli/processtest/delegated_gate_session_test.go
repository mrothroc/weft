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

	"wefthq.dev/weft/internal/plugin/plugintest/delegatedgate"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestDeclaredGateRunUsesProviderSession(t *testing.T) {
	if endpoint, ok := delegatedgate.ChildEndpoint(os.Args); ok {
		if err := delegatedgate.Serve(t.Context(), os.Stdin, os.Stdout, os.Stderr, endpoint); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	endpoint := delegatedgate.NewSessionEndpoint(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dir := filepath.Join(root, ".weft", "plugins", "delegated-fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "fixture")
	command := append([]string{self}, delegatedgate.ChildArgs(t.Name(), endpoint.SessionEndpoint())...)
	for i, arg := range command {
		command[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec "+strings.Join(command, " ")+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	mustAuthWrite(t, filepath.Join(dir, "plugin.yaml"), string(delegatedgate.Manifest(binary, "declared")))
	mustAuthWrite(t, filepath.Join(root, ".weft", "project-root"), "")
	host := filepath.Join(cliartifact.RepositoryPath("."), "weft")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, host, "gate", "run", "declared", "--surface", "review", "--evidence", `{"project_data":{},"review_kind":"fixture-kind"}`)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "WEFT_BUNDLED_PLUGIN_CACHE="+t.TempDir())
	stdout, err := cmd.Output()
	var result struct{ Code string }
	if err != nil || json.Unmarshal(stdout, &result) != nil || result.Code != "GATE_PASSED" ||
		endpoint.Authenticated() != 1 || endpoint.ReviewKind() != "fixture-kind" {
		t.Fatalf("standalone gate did not pass through the provider session with the expected kind: calls=%d kind=%q, error=%v, stdout=%s",
			endpoint.Authenticated(), endpoint.ReviewKind(), err, stdout)
	}
}
