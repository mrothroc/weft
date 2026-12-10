package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceRecoveryReclaimRefusesWorkerCredential(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", "fixture-worker-credential")
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	source := committedRuntimeSource(t)
	cmd := recoveryCommand(t, "recovery-reclaim")
	// A missing workspace lets the unguarded handler reach discovery without
	// giving it anything to reclaim.
	out, err := callRecoveryCommand(t, cmd, strings.Repeat("a", 32), "--root", source,
		"--expected-record", strings.Repeat("b", 64), "--discard")
	const want = "discard requires local operator process credentials"
	if err == nil || err.Error() != want || commandExitCode(err) != 1 || out != "" {
		t.Fatalf("reclaim error = %v, output = %q; want %q with exit 1 and no output", err, out, want)
	}
}

func TestRecoveryCommandsRefuseWorkerCredential(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", "fixture-worker-credential")
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	t.Setenv("WEFT_DB", "")
	source := committedRuntimeSource(t)
	workspaceID := strings.Repeat("a", 32)
	digest := strings.Repeat("b", 64)
	// Fixtures for commands with additional operands; membership comes from Cobra.
	operands := map[string][]string{
		"recover-binding":       {"00000000-0000-4000-8000-000000000001", "--expected-record", digest, "--reason", "test refusal"},
		"recovery-discard":      {workspaceID, "--expected-record", digest, "--reason", "test refusal"},
		"recovery-reclaim":      {workspaceID, "--expected-record", digest, "--discard"},
		"recovery-discard-held": {digest, "--expected-generation", "1", "--reason", "test refusal"},
	}
	// The held tmpdir discard shares worker release-hold's audited operator
	// exit contract; every other recovery command exits 1.
	exits := map[string]int{"recovery-discard-held": 5}
	for _, group := range []struct{ name, prefix string }{
		{"workspace", "recovery-"},
		{"adhoc", "recover-"},
	} {
		parent, rest, err := rootCmd.Find([]string{group.name})
		if err != nil || parent == rootCmd || len(rest) != 0 {
			t.Fatalf("could not find recovery command group %q: %v", group.name, err)
		}
		count := 0
		for _, cmd := range parent.Commands() {
			if !strings.HasPrefix(cmd.Name(), group.prefix) {
				continue
			}
			count++
			t.Run(group.name+"/"+cmd.Name(), func(t *testing.T) {
				args := append([]string{"--root", source}, operands[cmd.Name()]...)
				out, err := callRecoveryCommand(t, cmd, args...)
				if err == nil || !strings.HasSuffix(err.Error(), " requires local operator process credentials") ||
					commandExitCode(err) != max(1, exits[cmd.Name()]) || out != "" {
					t.Fatalf("recovery error = %v, output = %q; want local operator credential refusal with exit 1 and no output", err, out)
				}
			})
		}
		if count == 0 {
			t.Errorf("no recovery subcommands registered under %q", group.name)
		}
	}
}
