package weftlocal

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"

	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
)

func TestDocRegionsAdvertisedProperties(t *testing.T) {
	data, err := PluginFS.ReadFile("schemas/doc-regions.json")
	if err != nil {
		t.Fatal(err)
	}
	actions, err := paramcontract.Actions("doc-regions", data)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"list":   {"action", "include_untracked", "output"},
		"verify": {"action", "include_untracked", "output", "paranoid"},
		"sync":   {"action", "include_untracked", "output", "paranoid"},
	}
	if len(actions) != len(want) {
		t.Errorf("schema advertises %d actions, want %d", len(actions), len(want))
	}
	for action, properties := range want {
		t.Run(action, func(t *testing.T) {
			if got := paramcontract.Paths(actions[action]); !slices.Equal(got, properties) {
				t.Errorf("advertised properties = %v, want %v", got, properties)
			}
		})
	}
}

func TestDocRegionsHandler_JSONLPolicyExitEnvelope(t *testing.T) {
	root := t.TempDir()
	runDocRegionsGit(t, root, "init", "-q")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	gen := docregionstest.WriteGenerator(t, root, "tools/gen.sh", "#!/bin/sh\nprintf 'current\\n'\n")
	doc := "<!-- weft:generated id=fact -->\nstale\n<!-- /weft:generated id=fact -->\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	runDocRegionsGit(t, root, "add", "--", "docs/a.md")
	registry := fmt.Sprintf("version: 1\ngenerators:\n  fact: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}\n", gen)
	if err := os.WriteFile(filepath.Join(root, ".weft", "doc-generators.yaml"), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}

	plugin, err := New("", WithProjectRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	raw, err := plugin.HandleRequest(context.Background(), "doc-regions", json.RawMessage(`{"action":"verify","output":"jsonl"}`))
	if err != nil {
		t.Fatalf("HandleRequest: %v", err)
	}
	var envelope coreplugin.CLIControlEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("unmarshal CLI envelope: %v", err)
	}
	if envelope.CLI == nil {
		t.Fatal("missing CLI control")
	}
	if envelope.CLI.ExitCode != 1 {
		t.Fatalf("exit_code = %d, want 1", envelope.CLI.ExitCode)
	}
	if !strings.Contains(envelope.CLI.Stdout, `"code":"stale_region"`) || !strings.Contains(envelope.CLI.Stdout, `"severity":"HIGH"`) {
		t.Fatalf("stdout = %q", envelope.CLI.Stdout)
	}
	if !strings.Contains(envelope.CLI.Stderr, "Only declared regions") {
		t.Fatalf("stderr missing limitation: %q", envelope.CLI.Stderr)
	}
}

// TestDocRegionsHandler_ParanoidIsForwardedToTheLibrary closes the same
// accepted-but-not-honoured gap as the docregions CLI test, one layer up: the
// schema (plugins/weft-local/schemas/doc-regions.json) and consumed.json both
// declare `paranoid` for doc-regions.verify, so a handler that dropped
// `Paranoid: req.Paranoid` would still advertise a working --paranoid flag on
// `weft doc-regions verify` while running a single pass. The fixture is current
// on any single run, so only a forwarded flag can produce a finding.
func TestDocRegionsHandler_ParanoidIsForwardedToTheLibrary(t *testing.T) {
	root := t.TempDir()
	runDocRegionsGit(t, root, "init", "-q")
	for _, dir := range []string{".weft", "docs", "tools"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Alternates between consecutive runs, so the region is current on run 1 and
	// differs on run 2.
	script := "#!/bin/sh\nstate=\"$(dirname \"$0\")/.gen-state\"\n" +
		"if [ -f \"$state\" ]; then rm -f \"$state\"; printf 'SECOND\\n'; else : > \"$state\"; printf 'BODY\\n'; fi\n"
	gen := docregionstest.WriteGenerator(t, root, "tools/gen.sh", script)
	doc := "<!-- weft:generated id=fact -->\nBODY\n<!-- /weft:generated id=fact -->\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	runDocRegionsGit(t, root, "add", "--", "docs/a.md")
	registry := fmt.Sprintf("version: 1\ngenerators:\n  fact: {command: [%q], description: fixture, target: docs/a.md, timeout: 5s}\n", gen)
	if err := os.WriteFile(filepath.Join(root, ".weft", "doc-generators.yaml"), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}

	plugin, err := New("", WithProjectRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	single, err := plugin.HandleRequest(context.Background(), "doc-regions", json.RawMessage(`{"action":"verify","output":"jsonl"}`))
	if err != nil {
		t.Fatalf("HandleRequest (single pass): %v", err)
	}
	var singleEnvelope coreplugin.CLIControlEnvelope
	if err := json.Unmarshal(single, &singleEnvelope); err != nil {
		t.Fatalf("unmarshal single-pass envelope: %v", err)
	}
	if singleEnvelope.CLI == nil || singleEnvelope.CLI.ExitCode != 0 {
		t.Fatalf("single-pass exit code = %+v, want 0 (the fixture is current on one run)", singleEnvelope.CLI)
	}

	paranoid, err := plugin.HandleRequest(context.Background(), "doc-regions", json.RawMessage(`{"action":"verify","paranoid":true,"output":"jsonl"}`))
	if err != nil {
		t.Fatalf("HandleRequest (paranoid): %v", err)
	}
	var paranoidEnvelope coreplugin.CLIControlEnvelope
	if err := json.Unmarshal(paranoid, &paranoidEnvelope); err != nil {
		t.Fatalf("unmarshal paranoid envelope: %v", err)
	}
	if paranoidEnvelope.CLI == nil {
		t.Fatal("missing CLI control on the paranoid response")
	}
	if paranoidEnvelope.CLI.ExitCode != 1 {
		t.Fatalf("paranoid exit_code = %d, want 1 (0 means the handler accepted `paranoid` but did not forward it)", paranoidEnvelope.CLI.ExitCode)
	}
	if !strings.Contains(paranoidEnvelope.CLI.Stdout, `"code":"nondeterministic_generator"`) {
		t.Fatalf("paranoid stdout = %q, want a nondeterministic_generator finding", paranoidEnvelope.CLI.Stdout)
	}
}

func runDocRegionsGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}
