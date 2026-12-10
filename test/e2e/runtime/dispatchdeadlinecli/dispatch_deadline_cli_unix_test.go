//go:build unix

package dispatchdeadlinecli

import (
	"strings"
	"testing"

	fixture "wefthq.dev/weft/test/e2e/internal/dispatchdeadlinefixture"
)

func TestDispatchDeadlineCLISmoke(t *testing.T) {
	artifacts := fixture.Build(t)
	f := fixture.New(t, artifacts, "pool", "run_contract", true)
	output, err := f.CLIResult(t, "tasks", "dispatch", f.Config.Task, "--placement", "pool", "--executor", "deadline-codex")
	if err == nil {
		t.Fatalf("CLI dispatch unexpectedly succeeded: %s", output)
	}
	if !strings.Contains(output, "run_contract") || !strings.Contains(output, "weft-local") {
		t.Fatalf("provider/run_contract diagnostic missing: %s", output)
	}
	f.Close(t)
	var handshake bool
	var request, refusal string
	for _, event := range f.Events(t) {
		if event.Kind == "handshake_done" {
			handshake = true
		}
		if event.Kind == "request" && event.Method == "run_contract" {
			request = event.RequestID
		}
		if event.Kind == "smoke_refusal" {
			refusal = event.RequestID
		}
	}
	if !handshake || request == "" || request != refusal {
		t.Fatalf("CLI relay handshake/refusal evidence: handshake=%v request=%q refusal=%q", handshake, request, refusal)
	}
}
