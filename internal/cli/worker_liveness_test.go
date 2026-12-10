package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// cliFakeLiveness is a minimal TaskConsumerLiveness for the CLI tests. It mirrors
// the host's provider seam (internal/mcp/daemon_component_clients.go) without a
// running daemon, so the CLI can be driven against every state.
type cliFakeLiveness struct {
	found     bool
	lastSeen  time.Time
	workerID  string
	err       error
	provider  string
	askedRoot string
}

func (f *cliFakeLiveness) LastConsumerPulse(_ context.Context, projectRoot string) (daemonproto.WorkerLivenessResult, error) {
	f.askedRoot = projectRoot
	f.provider = "cli-test-provider"
	if f.err != nil {
		return daemonproto.WorkerLivenessResult{}, f.err
	}
	if !f.found {
		return daemonproto.WorkerLivenessResult{ProjectRoot: projectRoot, Found: false}, nil
	}
	lastSeen := f.lastSeen
	return daemonproto.WorkerLivenessResult{
		ProjectRoot: projectRoot,
		WorkerID:    f.workerID,
		LastSeen:    &lastSeen,
		Found:       true,
	}, nil
}

func (f *cliFakeLiveness) ProviderName() string { return "cli-test-provider" }

// withLivenessReader points the CLI at a bound fixture reader.
func withLivenessReader(t *testing.T, liveness consumerliveness.Client, policy consumerliveness.Policy) *consumerliveness.Reader {
	t.Helper()
	reader := consumerliveness.NewReader("/repo/cli-liveness", liveness, policy, nil)
	prev := workerLivenessReaderFactory
	workerLivenessReaderFactory = func() (*consumerliveness.Reader, error) { return reader, nil }
	t.Cleanup(func() { workerLivenessReaderFactory = prev })
	return reader
}

// Use the registered command's constructor so capability gates on the shared
// root cannot replace the handler under test.
func runWorkerLivenessCmd(t *testing.T) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newWorkerLivenessCommand()
	cmd.SetOut(&out)
	cmd.SetContext(t.Context())
	err := cmd.RunE(cmd, nil)
	return out.String(), err
}

// TestWorkerLivenessCommand_PrintsDocumentForEveryState asserts the CLI prints
// the SAME document the MCP action returns — the AC's "one answer in two
// renderings" — for live, stale, absent and unavailable.
func TestWorkerLivenessCommand_PrintsDocumentForEveryState(t *testing.T) {
	base := time.Date(2026, 10, 2, 20, 58, 5, 0, time.UTC)
	tests := []struct {
		name      string
		liveness  consumerliveness.Client
		wantState string
	}{
		{"live", &cliFakeLiveness{found: true, lastSeen: base.Add(-time.Second), workerID: "w-live"}, consumerliveness.StateLive},
		{"stale", &cliFakeLiveness{found: true, lastSeen: base.Add(-time.Hour), workerID: "w-stale"}, consumerliveness.StateStale},
		{"absent", &cliFakeLiveness{found: false}, consumerliveness.StateAbsent},
		{"unavailable", &cliFakeLiveness{err: errors.New("boom")}, consumerliveness.StateUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := withLivenessReader(t, tt.liveness, consumerliveness.Policy{
				StaleAfter: 10 * time.Minute,
				Now:        func() time.Time { return base },
			})
			raw, err := runWorkerLivenessCmd(t)

			// The document is printed in EVERY state, so a script can always read it.
			var got consumerliveness.Report
			if unmarshalErr := json.Unmarshal([]byte(raw), &got); unmarshalErr != nil {
				t.Fatalf("stdout is not the liveness document: %v\n%s", unmarshalErr, raw)
			}
			if got.State != tt.wantState {
				t.Fatalf("state = %q, want %q (out: %s)", got.State, tt.wantState, raw)
			}

			// CLI output and the shared seam must be the same document. Compare the
			// MARSHALLED bytes, not the structs: AgeSeconds is a *float64 and two
			// equal values at different addresses are not ==.
			viaSeam, seamErr := tool.Read(context.Background())
			if seamErr != nil {
				t.Fatalf("seam: %v", seamErr)
			}
			seamJSON, marshalErr := json.Marshal(viaSeam)
			if marshalErr != nil {
				t.Fatalf("marshal seam document: %v", marshalErr)
			}
			if trimmed := strings.TrimSpace(raw); trimmed != string(seamJSON) {
				t.Errorf("CLI document\n%s\ndiffers from the seam's\n%s", trimmed, seamJSON)
			}

			// Exit policy: only `unavailable` (a provider that could not be
			// consulted) is a non-zero exit.
			wantExit := 0
			if tt.wantState == consumerliveness.StateUnavailable {
				wantExit = 5
			}
			if wantExit == 0 {
				if err != nil {
					t.Fatalf("state %q returned %v; want success", tt.wantState, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("state %q returned no error; want exit %d", tt.wantState, wantExit)
			}
			var coded interface{ ExitCode() int }
			if !errors.As(err, &coded) {
				t.Fatalf("error %v does not carry an exit code; want %d", err, wantExit)
			}
			if gotExit := coded.ExitCode(); gotExit != wantExit {
				t.Fatalf("exit code = %d, want %d", gotExit, wantExit)
			}
		})
	}
}

// TestWorkerLivenessCommand_Registered asserts the verb is reachable as
// `weft worker liveness` and gated with the worker-lifecycle capability.
func TestWorkerLivenessCommand_Registered(t *testing.T) {
	found, _, err := rootCmd.Find([]string{"worker", "liveness"})
	if err != nil || found == nil || found.Name() != "liveness" {
		t.Fatalf("weft worker liveness is not registered: cmd=%v err=%v", found, err)
	}

	gated := false
	for _, g := range capabilityGatedCommands {
		if g.cmd == workerLivenessCmd {
			gated = true
			if g.capability != "daemon:worker-lifecycle" {
				t.Errorf("liveness gated with %q, want daemon:worker-lifecycle", g.capability)
			}
		}
	}
	if !gated {
		t.Errorf("workerLivenessCmd is not registered as a capability-gated command")
	}
}

// TestWorkerLivenessCommand_NoReader asserts the factory error path: with no
// App booted, the command reports the tool is unavailable rather than panicking.
func TestWorkerLivenessCommand_NoReader(t *testing.T) {
	saved := cliApp
	// A non-nil App with no liveness reader is the realistic "plugins disabled"
	// configuration: booted, but nothing to ask.
	cliApp = &app.App{}
	t.Cleanup(func() { cliApp = saved })

	prev := workerLivenessReaderFactory
	workerLivenessReaderFactory = defaultWorkerLivenessReader
	t.Cleanup(func() { workerLivenessReaderFactory = prev })

	if _, err := runWorkerLivenessCmd(t); err == nil ||
		!strings.Contains(err.Error(), "no consumer reader configured") {
		t.Fatalf("err = %v, want it to name the missing consumer reader", err)
	}
}

// TestWorkerLivenessCommand_BootsApp pins the startup contract the shipped
// binary depends on. Every other `weft worker` verb skips App boot (the whole
// top-level command is in skipAppInit), but liveness reads through the App's
// bound consumer reader, so it must opt back in; without that it fails at runtime with
// "application is not initialized" while every injected-factory test passes.
func TestWorkerLivenessCommand_BootsApp(t *testing.T) {
	if appInitSkipped(workerLivenessCmd) {
		t.Fatal("`weft worker liveness` skips App boot; it needs cliApp.WorkerLivenessReader()")
	}
	if !appInitSkipped(workerListCmd) {
		t.Fatal("`weft worker list` must still skip App boot; the opt-in must not widen to sibling verbs")
	}
}
