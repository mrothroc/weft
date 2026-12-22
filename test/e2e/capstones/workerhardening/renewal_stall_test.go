//go:build darwin || linux

package workerhardening

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/testutil/fixturephase"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestWorkerHardeningRenewalStallDiagnostic(t *testing.T) {
	b := buildHardeningBinaries(t, t.TempDir(), t.TempDir(), true)
	f := newHardeningScenario(t, b, 8)
	engine := filepath.Join(t.TempDir(), "fixture-engine")
	executortest.WriteFakeEngine(t, engine, "#!/bin/sh\nset -eu\nprintf 'ready\\n' >&3\nIFS= read -r finish\nprintf 'fixture result\\n'\n")
	// The other ends stay open until cleanup. This variant publishes only its
	// initial ready event and needs no commands.
	input, _ := hardeningStallPipe(t)
	_, output := hardeningStallPipe(t)

	// The held writer selects the existing fatal assertion in the child. The
	// parent requires that assertion, teardown evidence and the failure snapshot.
	//nolint:gosec // G702: this test built and verified its private core binary.
	cmd := exec.CommandContext(t.Context(), b.core, "-test.run=^TestWorkerHardeningRenewalCompanion$", "-test.count=1", "-test.v", "-test.timeout=90s")
	cmd.Dir = f.root
	cmd.Env = append(os.Environ(), "GO_WORKER_HARDENING_ACTIVE=1", "GO_WORKER_HARDENING_CASE=B/RecoveryLoad/ForcedStall",
		"GO_WORKER_HARDENING_ADAPTER_BINARY="+b.adapter, "GO_WORKER_HARDENING_PROVIDER="+b.provider,
		"GO_WORKER_HARDENING_MANIFEST="+b.manifest, "GO_WORKER_HARDENING_ENGINE="+engine, "WEFT_PROJECT_ROOT="+f.root)
	cmd.ExtraFiles = []*os.File{input, output}
	log, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("forced renewal child did not exit at a Go test assertion: %v\n%s", err, log)
	}
	assertHardeningStallDiagnostic(t, string(log))
}

func hardeningStallPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})
	return reader, writer
}

func assertHardeningStallDiagnostic(t *testing.T, log string) {
	t.Helper()
	assertions := []string{
		"confirmed deadline elapsed before test writer admission",
		"rolling renewal missing at the confirmed deadline",
		"long-running native lease lost under contention",
		"renewal receipt missed the confirmed deadline",
		"accepted renewal crossed confirmed authority",
	}
	var failure string
	var heldAt time.Time
	var holdDuration time.Duration
	var rows []string
	var providerTiming string
	for _, line := range strings.Split(log, "\n") {
		if timing, ok := strings.CutPrefix(line, "WH_RENEW_LEASE at="); ok {
			_, timing, _ = strings.Cut(timing, " elapsed=")
			elapsed, _, ok := strings.Cut(timing, ` ok=true worker="renewing-`)
			if d, err := time.ParseDuration(elapsed); ok && err == nil && d > 0 {
				providerTiming = line
			}
		}
		_, message, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok {
			continue
		}
		for _, assertion := range assertions {
			if strings.HasPrefix(message, assertion) {
				failure = message
			}
		}
		if raw, ok := strings.CutPrefix(message, "forced renewal writer held since="); ok {
			start, duration, _ := strings.Cut(raw, " duration=")
			heldAt, _ = time.Parse(time.RFC3339Nano, start)
			holdDuration, _ = time.ParseDuration(duration)
		}
		if row, ok := strings.CutPrefix(message, "renewal stall worker="); ok {
			rows = append(rows, row)
		}
	}
	if failure == "" || !strings.Contains(log, "deadline ledger worker=7 round=0 ") ||
		heldAt.IsZero() || holdDuration <= fixturephase.LeaseTTL || strings.Contains(log, "real writer ") ||
		strings.Contains(log, "WARNING: DATA RACE") {
		t.Fatalf("forced renewal stall did not prove healthy renewal, then expiry under a writer hold longer than the lease\n%s", log)
	}
	if len(rows) != 8 {
		t.Fatalf("forced renewal child hit %q with writer held %s, but emitted %d diagnostic rows, want 8", failure, holdDuration, len(rows))
	}
	var attemptedUnderHold bool
	for i, row := range rows {
		fields := strings.Fields(row)
		if len(fields) != 4 || fields[0] != strconv.Itoa(i) {
			t.Fatalf("invalid renewal stall row for worker %d: %q", i, row)
		}
		start, startOK := strings.CutPrefix(fields[1], "last_renewal_start=")
		inflight, inflightOK := strings.CutPrefix(fields[2], "rpc_in_flight=")
		heartbeat, heartbeatOK := strings.CutPrefix(fields[3], "heartbeat=")
		if !startOK || !inflightOK || !heartbeatOK || (inflight != "true" && inflight != "false") {
			t.Fatalf("invalid renewal stall fields: %q", row)
		}
		switch heartbeat {
		case "waiting_next_tick", "rpc_in_flight", "parked_for_release", "released":
		default:
			t.Fatalf("invalid heartbeat phase: %q", row)
		}
		if start != "none" {
			at, err := time.Parse(time.RFC3339Nano, start)
			if err != nil {
				t.Fatalf("invalid last renewal start: %q", row)
			}
			attemptedUnderHold = attemptedUnderHold || !at.Before(heldAt)
		}
	}
	if !attemptedUnderHold {
		t.Fatalf("no diagnostic row showed a renewal attempt during the writer hold: %v", rows)
	}
	if providerTiming == "" {
		t.Fatalf("no tagged provider RenewLease wall time for a successful renewal\n%s", log)
	}
	t.Logf("child hit %q with writer held %s\nrenewal stall worker=%s", failure, holdDuration, strings.Join(rows, "\nrenewal stall worker="))
	t.Log(providerTiming)
}
