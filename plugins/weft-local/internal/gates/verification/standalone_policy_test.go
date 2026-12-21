package verification

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const standalonePolicy = "verification:\n  commands:\n    - [./check, 'two words', '$*;', '']\n    - [./later]\n"

func TestStandaloneCommandsRefuseThenPass(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "go.mod"), "module example.invalid/fixture\n")
	writeFile(t, filepath.Join(root, "fixture.go"), "package fixture\n")
	writeFile(t, filepath.Join(root, ".weft", "verification.yaml"), standalonePolicy)
	writeFile(t, filepath.Join(root, "check"), `#!/bin/sh
[ "$#" -eq 3 ] && [ "$1" = 'two words' ] && [ "$2" = '$*;' ] && [ -z "$3" ] || exit 9
[ -z "${VERIFICATION_FIXTURE_SECRET+x}" ] || exit 8
[ "$PWD" = "$(/bin/pwd -P)" ] || exit 7
[ -s good ] || exit 17
`)
	writeFile(t, filepath.Join(root, "later"), "#!/bin/sh\nprintf ran > later-ran\n")
	direct := exec.CommandContext(t.Context(), filepath.Join(root, "check"), "two words", "$*;", "")
	direct.Dir = root
	var exit *exec.ExitError
	if err := direct.Run(); !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("fixture checker must exit 17 before the fix, got %v", err)
	}
	bin := stubVerificationGo(t)
	t.Setenv("VERIFICATION_FIXTURE_SECRET", "not-for-child")
	t.Setenv("PATH", bin)

	gate := &BuildTestGate{}
	input := VerificationInput{Root: root}
	bad, err := gate.Evaluate(t.Context(), input)
	if err != nil || !bad.Blocked || len(bad.Findings) != 1 ||
		!strings.Contains(bad.Findings[0].Message, "./check") || !strings.Contains(bad.Findings[0].Message, "17") {
		t.Fatalf("expected refusal naming ./check and exit 17, got %+v, %v", bad, err)
	}
	for _, marker := range []string{"later-ran", "go-calls"} {
		if _, err := os.Stat(filepath.Join(root, marker)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected %s after refusal: %v", marker, err)
		}
	}
	writeFile(t, filepath.Join(root, "good"), "fixed")
	good, err := gate.Evaluate(t.Context(), input)
	if err != nil || !good.Declared || !good.CheckSucceeded {
		t.Fatalf("expected declared pass, got %+v, %v", good, err)
	}
	if _, err := os.Stat(filepath.Join(root, "later-ran")); err != nil {
		t.Fatal(err)
	}
}

func TestStandalonePolicyPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, workflow, suffix string
		wantDeclared           bool
	}{
		{"no workflow", "", "", true},
		{"tier one omits block", ".weft/process.yaml", "", true},
		{"tier one empty block", ".weft/process.yaml", "verification: {}\n", false},
		{"tier one command", ".weft/process.yaml", "verification: {commands: [[./legacy-check]]}\n", true},
		{"tier two command", ".weft/workflows/default.yaml", "verification: {commands: [[./legacy-check]]}\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.workflow != "" {
				writeFile(t, filepath.Join(root, tc.workflow), commandPolicyWorkflow+tc.suffix)
			}
			writeFile(t, filepath.Join(root, "legacy-check"), "#!/bin/sh\nexit 7\n")
			writeFile(t, filepath.Join(root, "standalone-check"), "#!/bin/sh\nexit 0\n")
			writeFile(t, filepath.Join(root, ".weft", "verification.yaml"), "verification: {commands: [[./standalone-check]]}\n")
			t.Setenv("PATH", t.TempDir())
			result, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root})
			if err != nil || result.Declared != tc.wantDeclared ||
				result.Blocked != (tc.name == "tier one command") || result.NotApplicable == tc.wantDeclared {
				t.Fatalf("unexpected precedence result %+v, %v", result, err)
			}
		})
	}
}

func TestStandalonePolicyRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	decl := filepath.Join(t.TempDir(), "verification.yaml")
	writeFile(t, decl, "verification: {commands: [[/bin/true]]}\n")
	dir := filepath.Join(root, ".weft")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decl, filepath.Join(dir, "verification.yaml")); err != nil {
		t.Fatal(err)
	}
	_, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root})
	if err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("want symlink refusal, got %v", err)
	}
}

func TestStandaloneNoDeclarationParity(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.invalid/fixture\n")
	t.Setenv("PATH", stubVerificationGo(t))
	if _, err := exec.LookPath("golangci-lint"); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("fixture PATH contains a linter: %v", err)
	}
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root})
	if err != nil || !result.CheckSucceeded || result.Declared {
		t.Fatalf("expected default Go pass, got %+v, %v", result, err)
	}
	calls, err := os.ReadFile(filepath.Join(root, "go-calls"))
	if err != nil || string(calls) != "build ./...\ntest -timeout=19m0s -count=1 -v ./...\n" {
		t.Fatalf("default Go invocations: %q, %v", calls, err)
	}
}

func TestStandalonePolicyDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, declaration, diagnostic string
	}{
		{"syntax", "verification:\n  commands: [[./check, \"\\q\"]]\n", "yaml: line 2:"},
		{"argv", "verification:\n  commands: [[./check, 42]]\n", "verification.commands[0][1]: line 2, column 24"},
		{"second document", "verification: {commands: [[./check]]}\n---\n{}\n", "one YAML document"},
		{"empty", "verification: {commands: []}\n", "nonempty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".weft", "verification.yaml")
			writeFile(t, path, tc.declaration)
			_, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root})
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("want %s in diagnostic for %s, got %v", tc.diagnostic, path, err)
			}
		})
	}
}

func stubVerificationGo(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> go-calls\n")
	return bin
}
