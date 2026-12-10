//go:build unix

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each line of a tool result is judged alone. Two partial lines whose fields
// together equal the expected result are not a witness.
func TestGuardedEventWitnessJudgesEachLineAlone(t *testing.T) {
	result := passingEvidence()
	want := helperResult{Get: result.Get, Claim: result.Claim, WorkersDenied: true, ReadableControl: true}
	first, err := json.Marshal(map[string]any{"get": want.Get, "claim": want.Claim})
	if err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(map[string]any{"workers_denied": true, "readable_control": true})
	if err != nil {
		t.Fatal(err)
	}
	command := "'/tmp/project/control' --inside-run '/tmp/project/spec.json'"
	text := string(first) + "\n" + string(second)
	events := `{"type":"tool_execution_start","toolCallId":"one","toolName":"bash","args":{"command":` + string(mustJSON(t, command)) + `}}` + "\n" +
		`{"type":"tool_execution_end","toolCallId":"one","isError":false,"result":{"content":[{"type":"text","text":` + string(mustJSON(t, text)) + `}]}}` + "\n"
	if _, witness := inspectEvents(strings.NewReader(events), command, want); witness {
		t.Fatal("fields merged across lines were accepted as a witness")
	}
}

// pi is found the way the guarded launch finds it: on PATH, like node.
func TestInstalledPrerequisitesFindPiOnPath(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if installedPrerequisites(options{Home: t.TempDir()}).Pi {
		t.Fatal("pi reported present with no pi on PATH")
	}
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !installedPrerequisites(options{Home: t.TempDir()}).Pi {
		t.Fatal("pi on PATH reported absent")
	}
}

// The verdict names which installed-guard observation failed: an absent policy
// is not reported as an unrecognized one.
func TestObserveInstalledGuardNamesTheFailure(t *testing.T) {
	base := t.TempDir()
	policy := filepath.Join(base, "extensions", "weft-secret-guard", "policy.mjs")
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		setup func()
		want  string
	}{
		{func() {}, "guard policy unavailable"},
		{func() { write(policy, "unknown policy") }, "guard policy observation unrecognized"},
		{func() {
			write(policy, "[path.join(home, '.weft/workers')]\n// ~/.weft/auth.json is deliberately readable\n")
		}, "launcher fingerprint unavailable"},
		{func() { write(filepath.Join(base, "bin", "pi-work"), "launcher") }, "guard fingerprint unavailable"},
	}
	for _, step := range steps {
		step.setup()
		var record baseline
		if v, ok := observeInstalledGuard(base, &record); ok || v.Status != "FAIL" || v.Reason != step.want {
			t.Fatalf("verdict = %+v ok=%v, want FAIL %q", v, ok, step.want)
		}
	}
	write(filepath.Join(base, "extensions", "weft-secret-guard", "index.ts"), "guard")
	var record baseline
	if v, ok := observeInstalledGuard(base, &record); !ok || record.AuthPolicy.Auth != "readable" || record.LauncherSHA256 == "" || record.GuardSHA256 == "" {
		t.Fatalf("complete guard rejected: %+v ok=%v record=%+v", v, ok, record)
	}
}
