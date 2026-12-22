package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/redaction"
)

// Only the wrapper's focused invocation supplies these flags. Ordinary
// package tests (including the gate's base comparison) never launch lint.
var (
	lintCheck   = flag.Bool("lint-check", false, "run verification analyzers")
	lintBase    = flag.String("lint-base", "", "verified local diff base")
	lintLanding = flag.Bool("lint-landing", false, "use prepared landing tools")
	analyzeOnce = sync.OnceValues(analyze)
)

const resolver = "internal/scripts/golangci-lint-bin"

// A landing has a fresh HOME. Recognize only a provisioned keyed directory
// from the contributor recipe. Never execute a linter by name on PATH.
func landingBinDir(pin, root string) (string, error) {
	var found string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) || filepath.Base(dir) != "bin" {
			continue
		}
		cache := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
		if filepath.Base(filepath.Dir(filepath.Dir(dir))) != "weft" {
			continue
		}
		cmd := exec.Command(resolver, "dir", pin)
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache)
		b, err := cmd.Output()
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(b)) != dir {
			continue
		}
		physical, err := filepath.EvalSymlinks(filepath.Dir(dir))
		if err != nil || physical != filepath.Dir(dir) || physical == root || strings.HasPrefix(physical, root+"/") || found != "" {
			return "", errors.New("unsafe or ambiguous keyed install")
		}
		found = dir
	}
	if found == "" {
		return "", errors.New("provision the verified keyed bin directory on the landing PATH")
	}
	return found, nil
}

func resolveLinter(root string, landing bool) (string, error) {
	out, err := exec.Command("make", "--no-print-directory", "-s", "print-golangci-lint-version").Output()
	if err != nil {
		return "", err
	}
	pin := strings.TrimSpace(string(out))
	cmd := exec.Command(resolver, "resolve", pin)
	var keyedDir string
	if landing {
		keyedDir, err = landingBinDir(pin, root)
		if err != nil {
			return "", err
		}
		cache := filepath.Dir(filepath.Dir(filepath.Dir(keyedDir)))
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache)
	}
	out, err = cmd.Output()
	if err != nil {
		return "", fmt.Errorf("verified linter unavailable (%w), run make install-golangci-lint", err)
	}
	bin := strings.TrimSpace(string(out))
	if !filepath.IsAbs(bin) {
		return "", errors.New("invalid linter path")
	}
	if landing {
		dir := filepath.Dir(filepath.Dir(bin))
		physical, e := filepath.EvalSymlinks(bin)
		if e != nil || physical != bin || !strings.HasPrefix(filepath.Base(filepath.Dir(bin)), "bin.") || filepath.Dir(keyedDir) != dir {
			return "", errors.New("linter escaped keyed install")
		}
	}
	version, err := exec.Command(bin, "--version").Output()
	if err != nil || !strings.HasPrefix(string(version), "golangci-lint has version "+strings.TrimPrefix(pin, "v")+" ") {
		return "", errors.New("pinned linter version mismatch")
	}
	if err := exec.Command("internal/scripts/golangci-config-verify", bin).Run(); err != nil {
		return "", fmt.Errorf("verify .golangci.yml: %w", err)
	}
	return bin, nil
}

type issue struct {
	FromLinter, Text string
	Pos              struct {
		Filename     string
		Line, Column int
	}
}

func decodeReport(data []byte, rc int) ([]issue, error) {
	var report struct {
		Issues []issue
		Report struct {
			Linters []struct {
				Name    string
				Enabled bool
			}
		}
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, errors.New("invalid analyzer report")
	}
	enabled := map[string]bool{}
	for _, l := range report.Report.Linters {
		enabled[l.Name] = l.Enabled
	}
	if !enabled["errcheck"] || !enabled["gosec"] {
		return nil, errors.New("errcheck and gosec must both be enabled")
	}
	if report.Issues == nil || rc != 0 && rc != 42 || (rc == 42) != (len(report.Issues) > 0) {
		return nil, fmt.Errorf("inconsistent analyzer report (exit %d)", rc)
	}
	return report.Issues, nil
}

func analyze() ([]issue, error) {
	if flag.NArg() == 0 {
		return nil, errors.New("missing lint inputs")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(filepath.Dir(cwd))
	if filepath.Join(root, "tools/verification-go-test") != cwd {
		return nil, errors.New("unexpected lint root")
	}
	if err = os.Chdir(root); err != nil {
		return nil, err
	}
	defer func() { _ = os.Chdir(cwd) }()
	bin, err := resolveLinter(root, *lintLanding)
	if err != nil {
		return nil, err
	}
	cache, err := os.MkdirTemp("", "lint-cache-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(cache) }()
	args := []string{"run", "--build-tags=weft_repo_lint", "--config=.golangci.yml", "--allow-parallel-runners", "--output.json.path=stdout", "--show-stats=false", "--issues-exit-code=42"}
	if *lintBase != "" {
		args = append(args, "--new-from-rev="+*lintBase)
	}
	cmd := exec.Command(bin, append(args, flag.Args()...)...)
	cmd.Env = append(os.Environ(), "GOLANGCI_LINT_CACHE="+cache)
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	const limit = 16 << 20
	data, readErr := io.ReadAll(io.LimitReader(stream, limit+1))
	_ = stream.Close()
	err = cmd.Wait()
	if len(data) > limit || readErr != nil {
		return nil, errors.New("incomplete or oversized lint report")
	}
	if err != nil && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 42) {
		return nil, fmt.Errorf("golangci-lint could not evaluate: %w", err)
	}
	return decodeReport(data, cmd.ProcessState.ExitCode())
}

func checkAnalyzer(t *testing.T, group string) {
	t.Helper()
	if !*lintCheck {
		t.Skip("requires verification selectors")
	}
	issues, err := analyzeOnce()
	if err != nil {
		if group == "evaluation" {
			t.Fatal(redaction.SanitizeDiagnostic(err.Error()))
		}
		return
	}
	for _, i := range issues {
		category := i.FromLinter
		if category != "errcheck" && category != "gosec" {
			category = "other"
		}
		if category == group {
			msg := fmt.Sprintf("%s:%d:%d: %s: %s", i.Pos.Filename, i.Pos.Line, i.Pos.Column, i.FromLinter, i.Text)
			t.Fatalf("%.800s", strings.Join(strings.Fields(redaction.SanitizeDiagnostic(msg)), " "))
		}
	}
}

func TestRepositoryLintEvaluation(t *testing.T)             { checkAnalyzer(t, "evaluation") }
func TestRepositoryLintErrcheckUncheckedError(t *testing.T) { checkAnalyzer(t, "errcheck") }
func TestRepositoryLintGosec(t *testing.T)                  { checkAnalyzer(t, "gosec") }
func TestRepositoryLintOther(t *testing.T)                  { checkAnalyzer(t, "other") }
