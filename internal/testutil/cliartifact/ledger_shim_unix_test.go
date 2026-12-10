//go:build unix

package cliartifact

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestLedgerNestedProbe is re-executed by TestLedgerSurvivesScrubbedShim: the outer
// run, owned by the real owner, starts a nested go test through the go shim with
// the handoff and ledger variables removed; the nested run reports what its own
// handoff resolves.
func TestLedgerNestedProbe(t *testing.T) {
	marker := os.Getenv("LEDGER_PROBE_MARKER")
	switch os.Getenv("LEDGER_PROBE") {
	case "outer":
		var env []string
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			if name != contextEnv && name != ledgerEnv && name != "LEDGER_PROBE" {
				env = append(env, entry)
			}
		}
		cmd := exec.Command("go", "test", "-count=1", "-run", "^TestLedgerNestedProbe$", ".")
		cmd.Env = append(env, "LEDGER_PROBE=inner")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("nested go test through the shim: %v\n%s", err, out)
		}
	case "inner":
		handoff := os.Getenv(contextEnv)
		ledger, err := handoffLedger(handoff)
		report := strconv.Quote(handoff) + " " + strconv.Quote(ledger) + " " + strconv.Quote(errString(err))
		if err := os.WriteFile(marker, []byte(report), 0600); err != nil { // #nosec G703 -- the parent test's private marker path.
			t.Fatal(err)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestLedgerSurvivesScrubbedShim(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the owner and runs two nested go test invocations")
	}
	owner := guardedOwnerArtifact(t)
	ledger := filepath.Join(t.TempDir(), "ledger.jsonl")
	marker := filepath.Join(t.TempDir(), "marker")
	cmd := exec.Command(owner, "test", "-count=1", "-run", "^TestLedgerNestedProbe$", "./internal/testutil/cliartifact") // #nosec G702 -- the built owner with fixed arguments.
	cmd.Dir = artifacts.root
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name != contextEnv && name != shimEnv && name != realGoEnv && name != ledgerEnv {
			env = append(env, entry)
		}
	}
	cmd.Env = append(env, ledgerEnv+"="+ledger, "LEDGER_PROBE=outer", "LEDGER_PROBE_MARKER="+marker)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("owner run: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(marker) // #nosec G304 -- this test's private marker.
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.SplitN(string(raw), " ", 3)
	if len(fields) != 3 {
		t.Fatalf("marker %q", raw)
	}
	handoff, _ := strconv.Unquote(fields[0])
	got, _ := strconv.Unquote(fields[1])
	if handoff == "" || got != ledger {
		t.Fatalf("nested run resolved handoff %q ledger %q (%s), want %q", handoff, got, fields[2], ledger)
	}
}
