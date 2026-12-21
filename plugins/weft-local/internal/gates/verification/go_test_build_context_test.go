package verification

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerificationGateRunsInternalCLIThroughBuildContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOWORK", "off")
	t.Setenv("FIXTURE_BUILD_CONTEXT_HANDOFF", "")

	root := t.TempDir()
	cli := filepath.Join(root, "internal", "cli")
	policyPath := filepath.Join(root, ".weft", "process.yaml")
	writeFile(t, filepath.Join(root, "go.mod"), "module example.invalid/build-context\n\ngo 1.24.0\n")
	writeFile(t, policyPath, commandPolicyWorkflow)
	writeFile(t, filepath.Join(cli, "cli.go"), "package cli\nconst Changed = false\n")
	writeFile(t, filepath.Join(cli, "cli_test.go"), `package cli

import (
	"os"
	"testing"
)

func TestBuildContextHandoff(t *testing.T) {
	if Changed && os.Getenv("FIXTURE_BUILD_CONTEXT_HANDOFF") != "1" {
		t.Fatal("unsupported_test_build_configuration: missing handoff")
	}
	if err := os.WriteFile("handoff-ran", []byte("ran\n"), 0600); err != nil {
		t.Fatal(err)
	}
}
`)
	writeFile(t, filepath.Join(root, "tools", "cli-test-build-context", "main.go"), `package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	if len(os.Args) < 3 || os.Args[1] != "--" {
		fmt.Fprintln(os.Stderr, "expected -- followed by Go arguments")
		os.Exit(2)
	}
	cmd := exec.Command("go", os.Args[2:]...)
	cmd.Env = append(os.Environ(), "FIXTURE_BUILD_CONTEXT_HANDOFF=1")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			os.Exit(exited.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`)
	selectionGit(t, root, "init", "-q")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(cli, "cli.go"), "package cli\nconst Changed = true\n")
	input := VerificationInput{Root: root, BaseCommit: base}
	gate := &BuildTestGate{}

	t.Run("plain_fallback", func(t *testing.T) {
		got, err := gate.Evaluate(t.Context(), input)
		if err != nil {
			t.Fatalf("Evaluate() error = %v", err)
		}
		for _, finding := range got.Findings {
			if strings.Contains(finding.Message, "go test -timeout=4m30s -count=1 -v ./internal/cli") &&
				strings.Contains(finding.Message, "unsupported_test_build_configuration: missing handoff") {
				return
			}
		}
		t.Fatalf("Evaluate() findings = %+v, want missing handoff from plain go test", got.Findings)
	})

	t.Run("declared_wrapper", func(t *testing.T) {
		writeFile(t, policyPath, commandPolicyWorkflow+
			"verification: {go_test: [go, run, ./tools/cli-test-build-context, --, test]}\n")
		got, err := gate.Evaluate(t.Context(), input)
		if err != nil || !got.CheckSucceeded || len(got.Findings) != 0 {
			t.Fatalf("Evaluate() = %+v, %v, want successful checks", got, err)
		}
		marker, err := os.ReadFile(filepath.Join(cli, "handoff-ran"))
		if err != nil || string(marker) != "ran\n" {
			t.Fatalf("CLI test marker = %q, %v, want proof the test ran with the handoff", marker, err)
		}
	})
}
