package verification

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestVerificationGoTestPolicy(t *testing.T) {
	for _, tc := range []struct {
		name      string
		policy    string
		wantCalls string
		wantError []string
	}{
		{
			name:      "valid_prefix",
			policy:    `verification: {go_test: [./check, test, "two words", ""]}`,
			wantCalls: "go <build><./...>\ncheck <test><two words><><-v><./changed>\n",
		},
		{
			name:      "empty_list",
			policy:    `verification: {go_test: []}`,
			wantError: []string{"verification.go_test"},
		},
		{
			name:      "non_list",
			policy:    `verification: {go_test: check}`,
			wantError: []string{"verification.go_test"},
		},
		{
			name:      "non_string_element",
			policy:    `verification: {go_test: [./check, 42]}`,
			wantError: []string{"verification.go_test[1]"},
		},
		{
			name:      "blank_executable",
			policy:    `verification: {go_test: ["  ", test]}`,
			wantError: []string{"verification.go_test[0]"},
		},
		{
			name:      "nul_element",
			policy:    `verification: {go_test: [./check, "before\0after"]}`,
			wantError: []string{"verification.go_test[1]"},
		},
		{
			name:      "conflicting_keys",
			policy:    `verification: {commands: [[./check]], go_test: [./check, test]}`,
			wantError: []string{"verification.go_test", "commands"},
		},
		{
			name:      "unknown_key",
			policy:    `verification: {other: []}`,
			wantError: []string{"verification.other", "unknown key"},
		},
		{
			name:      "duplicate_key",
			policy:    `verification: {go_test: [./check], go_test: [./check, test]}`,
			wantError: []string{"verification.go_test", "duplicate key"},
		},
		{
			name:      "neither_key",
			policy:    `verification: {}`,
			wantCalls: "go <build><./...>\ngo <test><-v><./changed>\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var root, base string
			if tc.wantCalls != "" {
				if runtime.GOOS == "windows" {
					t.Skip("command fixture requires a POSIX shell")
				}
				root, base = selectionRepo(t)
				writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Changed = true\n")
				bin := t.TempDir()
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("FIXTURE_LEASE_SECRET", "fixture")
				writeFile(t, filepath.Join(bin, "go"), `#!/bin/sh
[ "$FIXTURE_LEASE_SECRET" = fixture ] || exit 1
{ printf 'go '; printf '<%s>' "$@"; printf '\n'; } >> calls
`)
				writeFile(t, filepath.Join(root, "check"), `#!/bin/sh
[ -z "${FIXTURE_LEASE_SECRET+x}" ] && [ "$TZ" = UTC ] || exit 1
{ printf 'check '; printf '<%s>' "$@"; printf '\n'; } >> calls
`)
			} else {
				root = t.TempDir()
			}
			policyPath := filepath.Join(root, ".weft", "process.yaml")
			writeFile(t, policyPath, commandPolicyWorkflow+tc.policy+"\n")
			got, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
			if len(tc.wantError) > 0 {
				want := append([]string{"schema", policyPath}, tc.wantError...)
				for _, part := range want {
					if err == nil || !strings.Contains(err.Error(), part) {
						t.Fatalf("Evaluate() error = %v, want schema error containing %q", err, want)
					}
				}
				if tc.name != "unknown_key" && strings.Contains(err.Error(), "unknown key") {
					t.Fatalf("Evaluate() rejected a known key: %v", err)
				}
				return
			}
			if err != nil || !got.CheckSucceeded || len(got.Findings) != 0 {
				t.Fatalf("Evaluate() = %+v, %v, want successful checks", got, err)
			}
			calls, err := os.ReadFile(filepath.Join(root, "calls"))
			if err != nil || string(calls) != tc.wantCalls {
				t.Fatalf("command calls = %q, %v, want %q", calls, err, tc.wantCalls)
			}
		})
	}
}
