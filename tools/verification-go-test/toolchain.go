package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"wefthq.dev/weft/internal/redaction"
)

const (
	pinUnresolved  = "toolchain_pin_unresolved"
	pinUnavailable = "pinned_toolchain_unavailable"
)

type toolchainError struct {
	Reason string
	Pin    string
	Cause  string
	Err    error
}

func (e *toolchainError) Unwrap() error { return e.Err }

func (e *toolchainError) Error() string {
	remedy := "restore the active toolchain directive and resolver"
	if e.Reason == pinUnavailable {
		remedy = "provision the pinned Go or restore permitted downloads"
	}
	return fmt.Sprintf("reason=%s pin=%s cause=%s (%s); fix: %s", e.Reason, e.Pin, e.Cause, diagnostic(e.Err), remedy)
}

// Output captures the first and last parts of stderr on failure. Keep the
// actionable Go explanation without publishing proxy addresses or credentials.
func diagnostic(err error) string {
	detail := err.Error()
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) != 0 {
		detail += ": " + string(exit.Stderr)
	}
	fields := strings.FieldsFunc(redaction.SanitizeDiagnostic(detail), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
	for i, field := range fields {
		if strings.Contains(field, "://") || strings.Contains(field, "@") {
			fields[i] = "[redacted]"
		}
	}
	s := strings.Join(fields, " ")
	if len(s) > 384 {
		return strings.ToValidUTF8(s[:384], "") + "..."
	}
	return s
}

// cliartifact resolves Go in this process. Keep the selected PATH through
// staging and delegation, then restore even on an early refusal.
func restoreBuildEnvironment() func() {
	var restore []func()
	for _, key := range []string{"PATH", "GOTOOLCHAIN", "GOROOT"} {
		value, present := os.LookupEnv(key)
		restore = append(restore, func() {
			if present {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
	return func() {
		for _, reset := range restore {
			reset()
		}
	}
}

func prepareBuildToolchain(stderr io.Writer) error {
	if err := selectPinnedGo(); err != nil {
		return err
	}
	return checkBuildToolchain(stderr)
}

func selectPinnedGo() error {
	if err := os.Setenv("GOTOOLCHAIN", "auto"); err != nil {
		return err
	}
	if err := os.Unsetenv("GOROOT"); err != nil {
		return err
	}
	const resolve = `
. ./internal/scripts/go-toolchain-pin.sh || exit 2
if ! go_toolchain_pin_resolve "$PWD"; then
    printf '%s\n' "$pin_reason" >&2
    exit 2
fi
printf '%s' "$pin"`
	out, err := exec.Command("bash", "-c", resolve).Output()
	if err != nil {
		return &toolchainError{Reason: pinUnresolved, Pin: "unknown", Cause: "resolve_directive", Err: err}
	}
	pin := string(out)
	unavailable := func(cause string, err error) error {
		return &toolchainError{Reason: pinUnavailable, Pin: pin, Cause: cause, Err: err}
	}

	// This lookup may fetch the requested distribution for the build. Only
	// this child gets a fixed version, so child modules can still switch up.
	cmd := exec.Command("go", "env", "GOROOT")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+pin)
	out, err = cmd.Output()
	if err != nil {
		// Go can report only "toolchain not available" with downloads disabled.
		if os.Getenv("GOPROXY") == "off" {
			err = fmt.Errorf("GOPROXY=off: %w", err)
		}
		return unavailable("toolchain_lookup_failed", err)
	}
	root := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(root) || strings.ContainsAny(root, "\r\n\x00"+string(os.PathListSeparator)) {
		return unavailable("invalid_goroot", errors.New("expected a single absolute GOROOT"))
	}
	bin := filepath.Join(root, "bin")
	driver := filepath.Join(bin, "go")
	info, err := os.Stat(driver)
	if err != nil {
		return unavailable("missing_executable", err)
	}
	if !info.Mode().IsRegular() {
		return unavailable("not_executable", errors.New("bin/go is not a regular file"))
	}
	if _, err := exec.LookPath(driver); err != nil {
		return unavailable("not_executable", err)
	}
	return os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}
