// Package nativecapture supplies engine-neutral process recorders for host tests.
package nativecapture

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/executor/executortest"
)

// NewNativeCapture creates one numbered native-engine recorder. body runs after
// capture with n set to the invocation number; it supplies fixture-specific
// output, writes or failures. Only tests import this package.
func NewNativeCapture(t testing.TB, body string) (binary, directory string) {
	t.Helper()
	directory = t.TempDir()
	return newNativeCapture(t, directory, "", body, nil), directory
}

// NewNativeCaptureWithReadiness is NewNativeCapture with a declared readiness
// argv: an invocation whose arguments exactly match readinessArgv exits 0 before
// the invocation counter or any capture file is written, so a readiness probe is
// answered without being counted as an engine turn. readinessArgv is the
// caller's declaration; the recorder stays engine-neutral and hard-codes no
// engine's command. Tests whose executor carries a readiness probe pass the
// engine's auth-status argv here.
func NewNativeCaptureWithReadiness(t testing.TB, body string, readinessArgv ...string) (binary, directory string) {
	t.Helper()
	directory = t.TempDir()
	return newNativeCapture(t, directory, "", body, readinessArgv), directory
}

// NewNamedNativeCapture shares a capture directory with independent named counters.
// Its stdin suffix preserves the multi-engine fixture's existing file contract.
// An optional readiness argv exits before any capture, just as in
// NewNativeCaptureWithReadiness.
func NewNamedNativeCapture(t testing.TB, directory, name, body string, readinessArgv ...string) string {
	t.Helper()
	if name == "" {
		t.Fatal("capture name must contain letters, digits, underscore or hyphen")
	}
	for _, ch := range name {
		valid := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-'
		if !valid {
			t.Fatal("invalid capture name")
		}
	}
	return newNativeCapture(t, directory, name, body, readinessArgv)
}

func newNativeCapture(t testing.TB, directory, name, body string, readinessArgv []string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "native")
	prefix, counter, prompt := "", "count", "prompt"
	if name != "" {
		prefix, counter, prompt = name+"-", name+".count", "stdin"
	}
	script := "#!/bin/sh\n" + executortest.ReadinessArgvPrefix(readinessArgv...) + `set -eu
WEFT_NATIVE_CAPTURE='` + strings.ReplaceAll(directory, "'", "'\\''") + `'
n=0
if [ -f "$WEFT_NATIVE_CAPTURE/` + counter + `" ]; then n=$(cat "$WEFT_NATIVE_CAPTURE/` + counter + `"); fi
n=$((n+1)); printf '%s' "$n" > "$WEFT_NATIVE_CAPTURE/` + counter + `"
printf '%s\000' "$@" > "$WEFT_NATIVE_CAPTURE/` + prefix + `$n.argv"
` + gitfixture.CaptureManagedGit + ` > "$WEFT_NATIVE_CAPTURE/` + prefix + `$n.git"
pwd > "$WEFT_NATIVE_CAPTURE/` + prefix + `$n.cwd"
cat > "$WEFT_NATIVE_CAPTURE/` + prefix + `$n.` + prompt + `"
` + body
	// The shared writer answers the Codex version probe and pays the OS
	// first-exec charge now, outside the adapter's fixed probe budget.
	executortest.WriteFakeEngine(t, binary, script)
	return binary
}

// CaptureFile names one independently recorded invocation fact.
func CaptureFile(directory string, invocation int, suffix string) string {
	return filepath.Join(directory, fmt.Sprintf("%d.%s", invocation, suffix))
}

// CaptureTempDir is an optional script fragment for NewNativeCapture bodies.
const CaptureTempDir = `printf '%s' "${TMPDIR-}" > "$WEFT_NATIVE_CAPTURE/$n.tmpdir"` + "\n"

// ManagedCodexCaches reads the engine's recorded TMPDIR for one turn.
func ManagedCodexCaches(t testing.TB, directory string, invocation int, runtimeRoot string) executortest.CodexCachePaths {
	t.Helper()
	temp, err := os.ReadFile(CaptureFile(directory, invocation, "tmpdir"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := executortest.ManagedCodexCaches(runtimeRoot, string(temp))
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

// NativeArgs preserves empty arguments, unlike whitespace tokenization.
func NativeArgs(t testing.TB, directory string, invocation int) []string {
	t.Helper()
	data, err := os.ReadFile(CaptureFile(directory, invocation, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 || data[len(data)-1] != 0 {
		t.Fatalf("invalid NUL argv capture: %q", data)
	}
	return strings.Split(string(data[:len(data)-1]), "\x00")
}

// AllNativeArgs concatenates invocations for cumulative settings assertions.
func AllNativeArgs(t testing.TB, directory string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, "count"))
	if err != nil {
		t.Fatal(err)
	}
	count, err := strconv.Atoi(string(data))
	if err != nil || count < 1 {
		t.Fatalf("invalid capture count %q: %v", data, err)
	}
	var args []string
	for n := 1; n <= count; n++ {
		args = append(args, NativeArgs(t, directory, n)...)
	}
	return args
}
