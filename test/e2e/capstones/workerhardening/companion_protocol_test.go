//go:build darwin || linux

package workerhardening

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
)

type hardeningReceipt struct {
	Arm, Evidence                string
	Workers, Completed, Renewals int
	Store                        string
}

func runHardeningCompanion(t *testing.T, b hardeningBinaries, binary, entry, arm, root string) hardeningReceipt {
	t.Helper()
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	engine := filepath.Join(t.TempDir(), "fixture-engine")
	executortest.WriteFakeEngine(t, engine, "#!/bin/sh\nset -eu\nprintf 'ready\\n' >&3\nIFS= read -r finish\nprintf 'fixture result\\n'\n")
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^"+entry+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), "GO_WORKER_HARDENING_ACTIVE=1", "GO_WORKER_HARDENING_CASE="+arm, "GO_WORKER_HARDENING_RECEIPT="+receipt, "GO_WORKER_HARDENING_ADAPTER_BINARY="+b.adapter, "GO_WORKER_HARDENING_PROVIDER="+b.provider, "GO_WORKER_HARDENING_MANIFEST="+b.manifest, "GO_WORKER_HARDENING_ENGINE="+engine, "WEFT_PROJECT_ROOT="+root)
	var output hardeningOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s active companion: %v\n%s", arm, err, hardeningAssertionLines(output.String()))
	}
	if strings.Contains(output.String(), "--- SKIP") || strings.Contains(output.String(), "no tests to run") {
		t.Fatalf("active companion did not execute: %s", output.String())
	}
	data, err := hardeningReadFile(filepath.Clean(receipt))
	if err != nil {
		t.Fatalf("missing active companion receipt: %v\n%s", err, output.String())
	}
	var out hardeningReceipt
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Arm != arm || out.Evidence != "Composed" || out.Workers < 8 || out.Store != filepath.Join(root, ".weft", "sdlc.db") {
		t.Fatalf("invalid companion receipt: %+v", out)
	}
	t.Logf("arm=%s evidence=Composed workers=%d completed=%d renewals=%d\n%s", arm, out.Workers, out.Completed, out.Renewals, output.String())
	return out
}

func hardeningCompanionFailureDiagnostics(t *testing.T) {
	var output hardeningOutput
	_, _ = output.Write([]byte(strings.Repeat("native ERROR legacy refusal\n", 12)))
	logger := slog.New(slog.NewTextHandler(&output, nil))
	logger.Error("worker run failed", "peer", 2, "reason", "renewal_unavailable")
	logger.Warn("quoted level=ERROR is not an error")
	logger.Info("unrelated companion progress")
	_, _ = output.Write([]byte("native ERROR thirteenth refusal\nfixture_test.go:42: assertion\n"))
	// Outcome-ordering diagnostics carry the peer index, loss reason and the
	// shared elapsed clock; the milestone timeline rides as indented
	// continuations under the fatal line. Both must survive the filter.
	_, _ = output.Write([]byte("    worker_hardening_result_companion_test.go:1181: peer 3 lost authority during outcome ordering: reason=renewal_unavailable phase=cleanup_pending lease_id=24404e57fb18f961 observed_at=unset elapsed_ms=45678\n"))
	_, _ = output.Write([]byte("    worker_hardening_result_companion_test.go:1182: confirmed completion returned a late-loss outcome: resolved=expired result=<nil>\n        ordering checkpoint_barrier@123ms\n        ordering wait_peers_start@124ms\n        ordering target_outcome@30000ms\n"))

	var slogError string
	for _, line := range strings.Split(output.String(), "\n") {
		if strings.Contains(line, "msg=\"worker run failed\"") {
			slogError = line
		}
	}
	got := hardeningAssertionLines(output.String())
	if slogError == "" || !strings.Contains(got, slogError) {
		t.Fatalf("structured companion error was dropped: %q; retained %q", slogError, got)
	}
	if !strings.Contains(got, "fixture_test.go:42: assertion") || strings.Count(got, "native ERROR legacy refusal") != 12 {
		t.Fatalf("ordinary companion diagnostics changed: %q", got)
	}
	for _, want := range []string{
		"peer 3 lost authority during outcome ordering",
		"reason=renewal_unavailable",
		"phase=cleanup_pending",
		"elapsed_ms=45678",
		"ordering checkpoint_barrier@123ms",
		"ordering wait_peers_start@124ms",
		"ordering target_outcome@30000ms",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("outcome-ordering diagnostic was dropped: %q; retained %q", want, got)
		}
	}
	for _, excluded := range []string{"quoted level=ERROR", "unrelated companion progress", "thirteenth refusal"} {
		if strings.Contains(got, excluded) {
			t.Errorf("retained unrelated diagnostic %q", excluded)
		}
	}
}

// A joined error printed with %v keeps its members on separate lines and only
// the first carries the _test.go location. The filter must retain the indented
// continuation lines that Go's testing package writes beneath that first line,
// alongside the slog level=ERROR line, without keeping unrelated diagnostics.
func TestHardeningAssertionLinesKeepsJoinedErrorContinuations(t *testing.T) {
	var output hardeningOutput
	joined := errors.Join(
		errors.New("C cause: workflow reconciliation entry omitted"),
		errors.New("D cause: disposition refused after a confirmed terminal"),
	)
	_, _ = fmt.Fprintf(&output, "    wefthq.dev/weft/core/worker/worker_hardening_result_companion_test.go:501: runner returned without genuine repair frontier: %s\n", strings.ReplaceAll(joined.Error(), "\n", "\n        "))
	logger := slog.New(slog.NewTextHandler(&output, nil))
	logger.Error("companion disposition failed", "error", errors.New("renewal record write failed"))
	_, _ = output.Write([]byte("WARNING: DATA RACE\n"))
	_, _ = output.Write([]byte("ordinary companion progress\n"))

	got := hardeningAssertionLines(output.String())
	for _, want := range []string{
		"worker_hardening_result_companion_test.go:501: runner returned without genuine repair frontier",
		"WARNING: DATA RACE",
		"C cause: workflow reconciliation entry omitted",
		"D cause: disposition refused after a confirmed terminal",
		`msg="companion disposition failed"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("retained assertion lines dropped %q; got %q", want, got)
		}
	}
	if strings.Contains(got, "ordinary companion progress") {
		t.Errorf("retained unrelated diagnostic: %q", got)
	}
}
