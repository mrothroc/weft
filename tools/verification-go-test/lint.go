//go:build weft_repo_lint

package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/mod/modfile"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/redaction"
)

// Keep the override local to lint, including subprocesses launched by the
// analyzer. The original test invocation and the nested Go shim are unchanged.
func lintEnv() []string {
	return append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0="+os.DevNull,
		"GIT_CONFIG_KEY_1=core.fsmonitor", "GIT_CONFIG_VALUE_1=false", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_OPTIONAL_LOCKS=0")
}

func gitRead(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Env = lintEnv()
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}

// The gate sends directory selectors to the candidate and import paths to
// its detached base comparison. Never reinterpret a Go flag as a package.
func lintPackages(args []string) (pkgs []string, base bool, err error) {
	if len(args) < 4 || !strings.HasPrefix(args[0], "-timeout=") || args[1] != "-count=1" || args[2] != "-v" {
		return nil, false, errors.New("unexpected verification flags")
	}
	if d, e := time.ParseDuration(strings.TrimPrefix(args[0], "-timeout=")); e != nil || d <= 0 {
		return nil, false, errors.New("invalid timeout")
	}
	pkgs = args[3:]
	if slices.Equal(pkgs, []string{"./..."}) {
		data, e := os.ReadFile("go.work")
		if e != nil {
			return nil, false, e
		}
		work, e := modfile.ParseWork("go.work", data, nil)
		if e != nil {
			return nil, false, e
		}
		pkgs = nil
		for _, use := range work.Use {
			if !filepath.IsLocal(use.Path) {
				return nil, false, errors.New("nonlocal workspace member")
			}
			dir := filepath.Clean(use.Path)
			if dir == "." {
				pkgs = append(pkgs, "./...")
			} else {
				pkgs = append(pkgs, "./"+dir+"/...")
			}
		}
		if !slices.Contains(pkgs, "./...") {
			return nil, false, errors.New("missing root module")
		}
		return pkgs, false, nil
	}
	for i, p := range pkgs {
		imp := p == "wefthq.dev/weft" || strings.HasPrefix(p, "wefthq.dev/weft/")
		if i == 0 {
			base = imp
		}
		relative := p == "." || strings.HasPrefix(p, "./")
		clean := p == "." || filepath.Clean(p) == strings.TrimPrefix(p, "./")
		if imp != base || (!imp && !relative) || !clean || !filepath.IsLocal(p) ||
			strings.Contains(p, "...") || strings.ContainsAny(p, "\r\n\\") {
			return nil, false, fmt.Errorf("unexpected selector %q", p)
		}
	}
	return pkgs, base, nil
}

// A lease is created from a full OID. Require the creation record, since
// the oldest remaining commit after reflog expiry could omit earlier edits.
// A detached landing instead has a candidate and base pinned by gitland.
func lintRevision(branch, head string) (string, bool, error) {
	var base string
	landing := false
	if strings.HasPrefix(branch, "weft/lease/") {
		log, err := gitRead("reflog", "show", "--format=%H %gs", "refs/heads/"+branch)
		if err != nil {
			return "", false, err
		}
		lines := strings.Split(log, "\n")
		oid, msg, _ := strings.Cut(lines[len(lines)-1], " ")
		if msg == "branch: Created from "+oid {
			base = oid
		}
	} else if branch == "HEAD" {
		refs, err := gitRead("for-each-ref", "--points-at="+head, "--format=%(refname)", "refs/weft/land/*/candidate")
		if err != nil {
			return "", false, err
		}
		if strings.Contains(refs, "\n") {
			return "", false, errors.New("ambiguous landing")
		}
		if refs != "" {
			landing = true
			base, err = gitRead("rev-parse", "--verify", strings.TrimSuffix(refs, "candidate")+"base^{commit}")
			if err != nil {
				return "", false, err
			}
		}
	}
	if base != "" {
		oid, err := hex.DecodeString(base)
		if err != nil || (len(oid) != 20 && len(oid) != 32) {
			return "", false, errors.New("invalid revision")
		}
		base = hex.EncodeToString(oid)
		if _, err := gitRead("merge-base", "--is-ancestor", base, head); err != nil {
			return "", false, err
		}
	}
	return base, landing, nil
}

var checks = []string{"TestRepositoryLintEvaluation", "TestRepositoryLintErrcheckUncheckedError", "TestRepositoryLintGosec", "TestRepositoryLintOther"}

func repositoryLint(args []string) error {
	return runRepositoryLint(args, os.Stderr)
}

func runRepositoryLint(args []string, stderr io.Writer) error {
	pkgs, comparison, err := lintPackages(args)
	if err != nil {
		return err
	}
	branch, err := gitRead("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	if comparison {
		if branch != "HEAD" {
			return errors.New("base comparison must be detached")
		}
		return nil
	}
	head, err := gitRead("rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	base, landing, err := lintRevision(branch, head)
	if err != nil {
		return err
	}
	if base == "" {
		_, _ = fmt.Fprintln(stderr, "lint: no creation commit, checking all issues in selected packages")
	}
	if _, err = gitRead("status", "--porcelain"); err != nil {
		return err
	}
	if _, err = gitRead("ls-files", "-z", "--", "*.go"); err != nil {
		return err
	}
	extra, err := gitRead("ls-files", "-z", "--others", "--exclude-standard", "--", "*.go")
	if err != nil {
		return err
	}
	if strings.ContainsAny(extra, "\r\n") {
		return errors.New("unsupported untracked Go filename")
	}
	cmd := exec.Command("go", "test", "-count=1", "-v", "-json", "-run", "^("+strings.Join(checks, "|")+")$", "./tools/verification-go-test", "-args", "-lint-check")
	// Only the test binary consumes these inputs. Keep selectors after the flag terminator.
	cmd.Args = append(cmd.Args, "-lint-base="+base, fmt.Sprintf("-lint-landing=%t", landing), "--")
	cmd.Args = append(cmd.Args, pkgs...)
	cmd.Env = lintEnv()
	if os.Getenv("XDG_CACHE_HOME") == "" {
		cmd.Env = append(cmd.Env, "XDG_CACHE_HOME="+filepath.Join(os.Getenv("HOME"), ".cache"))
	}
	cmd.Stderr = stderr
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	var report strings.Builder
	reportErr := checkEvents(stream, &report)
	_ = stream.Close()
	if err = cmd.Wait(); err != nil {
		_, _ = io.WriteString(stderr, report.String())
		return fmt.Errorf("analyzer checks: %w", err)
	}
	if reportErr != nil {
		return reportErr
	}
	length := exec.Command("internal/scripts/lint-file-length")
	length.Env = append(lintEnv(), "LINT_FILE_LENGTH_EXTRA_FILES="+strings.ReplaceAll(extra, "\x00", "\n"))
	length.Stdout = stderr
	reportCapture := execproc.NewCapture(64<<10, stderr)
	length.Stderr = reportCapture
	err = length.Run()
	if length.ProcessState != nil && length.ProcessState.ExitCode() == 1 && reportCapture.Complete() {
		writeLengthPrecheck(stderr, reportCapture.String())
	}
	return err
}

// Only the guard's violation block describes a lint rejection. Keep complete
// lines from the retained prefix even when the rest of the report was large.
func writeLengthPrecheck(w io.Writer, report string) {
	const header = "WEFT_GO_TEST_PRECHECK/v1 lint "
	var count int
	first, report, ok := strings.Cut(report, "\n")
	if !ok {
		return
	}
	const banner = "ERROR: lint-file-length found %d violation(s):"
	if _, err := fmt.Sscanf(first, banner, &count); err != nil || count <= 0 || first != fmt.Sprintf(banner, count) {
		return
	}
	lines := []string{}
	body := []byte("[]")
	for count > 0 && len(lines) < 8 {
		count--
		line, rest, complete := strings.Cut(report, "\n")
		if !complete || !strings.HasPrefix(line, "  ") {
			break
		}
		report = rest
		line = line[2:]
		if len(line) > 4096 || !utf8.ValidString(line) || redaction.SanitizeDiagnostic(line) != line {
			continue
		}
		lines = append(lines, line)
		next, err := json.Marshal(lines)
		if err != nil || len(header)+len(next) > 16<<10 {
			break
		}
		body = next
	}
	_, _ = fmt.Fprintf(w, "%s%s\n", header, body)
}

func checkEvents(r io.Reader, w io.Writer) error {
	dec := json.NewDecoder(io.LimitReader(r, 1<<20))
	passed := map[string]bool{}
	for {
		var event struct{ Action, Test, Output string }
		err := dec.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if event.Action == "output" || event.Action == "build-output" {
			_, _ = io.WriteString(w, event.Output)
		}
		if event.Action == "pass" {
			passed[event.Test] = true
		}
	}
	for _, name := range checks {
		if !passed[name] {
			return fmt.Errorf("missing pass for %s", name)
		}
	}
	return nil
}
