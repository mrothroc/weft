package verification

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	review "wefthq.dev/weft/plugins/weft-local/internal/review"
	execcore "wefthq.dev/weft/plugins/weft-local/internal/verification"
)

const commandPolicyWorkflow = `process: {name: fixture}
initial: ready
states:
  - {name: ready}
  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: ready, to: [done]}
`

func TestRunCommandMissingExecutableIsHumanDecision(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	raw := execcore.RunCommand(t.Context(), root, commandTimeout, "go", "build", "./...")
	if !errors.Is(raw.RunErr, exec.ErrNotFound) || raw.ExitCode() != -1 || raw.Stdout != "" || raw.Stderr != "" {
		t.Fatalf("expected bare PATH lookup error: %+v", raw)
	}
	findings := runCommand(t.Context(), root, commandTimeout, "go", "build", "./...")
	assertLaunchFinding(t, findings, "go build ./...", raw.RunErr.Error())
}

func TestRunCommandNonExecutableIsHumanDecision(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission and interpreter checks")
	}
	for _, tc := range []struct {
		name string
		mode os.FileMode
		body string
	}{
		{"permission", 0600, "not executable\n"},
		{"interpreter", 0700, "#!/nonexistent-fixture-interpreter\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "check")
			if err := os.WriteFile(file, []byte(tc.body), tc.mode); err != nil {
				t.Fatal(err)
			}
			raw := execcore.RunCommand(t.Context(), root, commandTimeout, file)
			if raw.RunErr == nil || raw.ExitCode() != -1 {
				t.Fatalf("expected start error: %+v", raw)
			}
			assertLaunchFinding(t, runCommand(t.Context(), root, commandTimeout, file), file, raw.RunErr.Error())
		})
	}
}

func assertLaunchFinding(t *testing.T, findings []review.Finding, command, diagnostic string) {
	t.Helper()
	if len(findings) != 1 || findings[0].Severity != "INFO" || findings[0].Category != "environment" ||
		findings[0].ActionClass != "HUMAN_DECISION" || !strings.Contains(findings[0].Message, command) ||
		!strings.Contains(findings[0].Message, diagnostic) {
		t.Fatalf("want one diagnostic INFO/environment/HUMAN_DECISION for %q: %+v", command, findings)
	}
}

func TestRunCommandSilentChildExit127(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "check")
	writeFile(t, file, "#!/bin/sh\nexit 127\n")
	raw := execcore.RunCommand(t.Context(), root, commandTimeout, file)
	var exited *exec.ExitError
	if !errors.As(raw.RunErr, &exited) || raw.ExitCode() != 127 {
		t.Fatalf("expected child exit 127: %+v", raw)
	}
	findings := runCommand(t.Context(), root, commandTimeout, file)
	if len(findings) != 1 || findings[0].ActionClass != "AUTO_FIX" || !strings.Contains(findings[0].Message, "exit status 127") {
		t.Fatalf("want a diagnostic for silent child exit 127: %+v", findings)
	}
}

func TestVerificationDeclaredCommandsReplaceGo(t *testing.T) {
	for _, module := range []bool{false, true} {
		name := "markdown"
		if module {
			name = "go"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			t.Setenv("FIXTURE_LEASE_SECRET", "fixture")
			writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf go > go-invoked\n")
			writeFile(t, filepath.Join(root, "check"), "#!/bin/sh\n[ -z \"${FIXTURE_LEASE_SECRET+x}\" ] || exit 1\nprintf '%s:%s:%s\\n' \"$1\" \"$2\" \"$3\" >> commands\n")
			writeFile(t, filepath.Join(root, ".weft", "process.yaml"), commandPolicyWorkflow+`verification:
  commands:
    - [./check, first, "two words", "$*;"]
    - [./check, second, "", done]
`)
			if module {
				writeFile(t, filepath.Join(root, "go.mod"), "module example.invalid/fixture\n")
			}
			findings, err := (&BuildTestGate{}).Check(t.Context(), VerificationInput{Root: root})
			if err != nil || len(findings) != 0 {
				t.Fatalf("declared verification failed: findings=%+v err=%v", findings, err)
			}
			data, err := os.ReadFile(filepath.Join(root, "commands"))
			if err != nil || string(data) != "first:two words:$*;\nsecond::done\n" {
				t.Fatalf("declared commands did not run in order from root: %q, %v", data, err)
			}
			if _, err := os.Stat(filepath.Join(root, "go-invoked")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected Go invocation: %v", err)
			}
		})
	}
}

func TestVerificationConfigurationTierAndShape(t *testing.T) {
	for _, tc := range []struct {
		name   string
		suffix string
		want   string
		key    string
	}{
		{"syntax", "verification: [\n", "YAML syntax", "verification.commands"},
		{"argv", "verification:\n  commands: [[./check], [./check, 42]]\n", "schema", "verification.commands[1][1]"},
		{"scalar", "verification: {commands: [check]}\n", "schema", "verification.commands[0]"},
		{"null", "verification: {commands: null}\n", "schema", "verification.commands"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, ".weft", "process.yaml")
			writeFile(t, file, commandPolicyWorkflow+tc.suffix)
			writeFile(t, filepath.Join(root, "check"), "#!/bin/sh\nprintf marker > ran\n")
			t.Setenv("PATH", t.TempDir())
			_, err := (&BuildTestGate{}).Check(t.Context(), VerificationInput{Root: root})
			if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %s error for %s at %s, got %v", tc.want, file, tc.key, err)
			}
			if _, err := os.Stat(filepath.Join(root, "ran")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("command ran before full validation: %v", err)
			}
		})
	}
}

func TestVerificationNonGoIsNotApplicable(t *testing.T) {
	for _, tc := range []struct {
		name, file, config string
	}{
		{"absent", "", ""},
		{"empty", ".weft/process.yaml", "verification: {commands: []}\n"},
		{"tier_two", ".weft/workflows/default.yaml", "verification: {commands: [[go, version]]}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			writeFile(t, filepath.Join(root, "README.md"), "# Fixture\n")
			writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf go > go-invoked\n")
			if tc.file != "" {
				writeFile(t, filepath.Join(root, tc.file), commandPolicyWorkflow+tc.config)
			}
			findings, err := (&BuildTestGate{}).Check(t.Context(), VerificationInput{Root: root})
			if _, statErr := os.Stat(filepath.Join(root, "go-invoked")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("unexpected Go invocation: %v", statErr)
			}
			if err == nil || !strings.Contains(err.Error(), "no go.mod at the project root") || len(findings) != 0 {
				t.Fatalf("want explicit not-applicable decision, got findings=%+v err=%v", findings, err)
			}
		})
	}
}

func TestVerificationDeclaredCommandFailureStops(t *testing.T) {
	for _, tc := range []struct {
		name, executable, action, diagnostic string
	}{
		{"missing", "fixture-missing-tool", "HUMAN_DECISION", "executable file not found"},
		{"exit", "./check", "AUTO_FIX", "bad input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("PATH", t.TempDir())
			writeFile(t, filepath.Join(root, "check"), "#!/bin/sh\nprintf 'bad input\\n' >&2\nexit 1\n")
			writeFile(t, filepath.Join(root, "later"), "#!/bin/sh\nprintf marker > ran\n")
			writeFile(t, filepath.Join(root, ".weft", "process.yaml"), commandPolicyWorkflow+
				"verification: {commands: [["+tc.executable+"], [./later]]}\n")
			findings, err := (&BuildTestGate{}).Check(t.Context(), VerificationInput{Root: root})
			if err != nil || len(findings) != 1 || findings[0].ActionClass != tc.action ||
				!strings.Contains(findings[0].Message, tc.executable) || !strings.Contains(findings[0].Message, tc.diagnostic) {
				t.Fatalf("unexpected result for first declared command: findings=%+v err=%v", findings, err)
			}
			if _, err := os.Stat(filepath.Join(root, "ran")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("later command ran after a failed check: %v", err)
			}
		})
	}
}

func TestVerificationGoFallbackKeepsExistingCommands(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeFile(t, filepath.Join(root, "go.mod"), "module example.invalid/fixture\n")
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> calls\n")
	findings, err := (&BuildTestGate{}).Check(t.Context(), VerificationInput{Root: root})
	if err != nil || len(findings) != 0 {
		t.Fatalf("Go fallback failed: findings=%+v err=%v", findings, err)
	}
	calls, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil || string(calls) != "build ./...\ntest -timeout=19m0s -v ./...\n" {
		t.Fatalf("Go fallback commands = %q, %v", calls, err)
	}
}
