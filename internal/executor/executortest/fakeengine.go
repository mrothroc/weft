package executortest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

// fakeEngineWarmUpEnv makes a fake engine exit before its body runs.
const fakeEngineWarmUpEnv = "WEFT_FAKE_ENGINE_WARMUP"

const codexVersionProbe = `if [ "${1:-}" = --version ]; then echo 'codex-cli 0.172.0'; exit; fi` + "\n"

// WithCodexVersion answers Codex's metadata probe before any fixture turn runs.
func WithCodexVersion(script string) string {
	shebang, body, ok := strings.Cut(script, "\n")
	if !ok || strings.HasPrefix(body, codexVersionProbe) {
		return script
	}
	return shebang + "\n" + codexVersionProbe + body
}

// ReadinessArgvPrefix renders a POSIX sh guard that exits 0 when the invocation
// arguments exactly match argv. A fake engine places it before its body so a
// declared readiness probe (for example codex `login status`) is answered
// without running a work turn or recording an invocation. The caller declares
// the argv, so the helper stays engine-neutral. An empty argv renders no guard.
func ReadinessArgvPrefix(argv ...string) string {
	if len(argv) == 0 {
		return ""
	}
	conditions := make([]string, 0, len(argv)+1)
	conditions = append(conditions, `[ "$#" -eq `+strconv.Itoa(len(argv))+` ]`)
	for index, arg := range argv {
		conditions = append(conditions, `[ "${`+strconv.Itoa(index+1)+`:-}" = `+readinessShellQuote(arg)+` ]`)
	}
	return "if " + strings.Join(conditions, " && ") + "; then exit 0; fi\n"
}

// WithReadinessArgv inserts a ReadinessArgvPrefix immediately after the script's
// shebang, so a fake engine answers a declared readiness argv before it runs its
// body. An empty argv returns script unchanged.
func WithReadinessArgv(script string, argv ...string) string {
	if len(argv) == 0 {
		return script
	}
	shebang, body, ok := strings.Cut(script, "\n")
	if !ok {
		return script
	}
	return shebang + "\n" + ReadinessArgvPrefix(argv...) + body
}

func readinessShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// WriteFakeEngine writes and warms a #!/bin/sh fake engine that answers the
// Codex adapter's version probe before entering the fixture body.
func WriteFakeEngine(t testing.TB, path, script string) {
	t.Helper()
	WriteFakeExecutable(t, path, WithCodexVersion(script))
}

// WriteFakeExecutable writes and warms a #!/bin/sh test executable with its own
// argument handling, such as a Git shim or a Codex version policy fixture.
//
// Negative-path tests give a fake engine a deliberately small budget (a few
// hundred milliseconds) to prove a timeout. macOS charges the FIRST exec of a
// freshly written executable for a one-time check that a second exec of the
// same file does not pay. Measured on macOS 26.6 (M4 Max), 2026-10-25: first
// exec median 179ms idle and ~1.9s with 16 new executables launched at once,
// against 8ms for the second exec; macOS 27 measured ~105ms. Under make check's
// parallel packages that charge consumed the whole budget before the fake ran
// its first line, so tests observed "never started" or lost the fake's stderr.
// Paying it here keeps the timed run measuring the adapter, not the OS, without
// widening any budget.
//
// The warm-up run exits on the guard inserted after the #! line, so the body's
// writes, markers and output never happen during it.
func WriteFakeExecutable(t testing.TB, path, script string) {
	t.Helper()
	guarded, ok := warmUpGuarded(t, path, script)
	if !ok {
		return
	}
	if err := execproc.WriteExecutable(path, guarded, 0o700); err != nil {
		t.Fatalf("write fake engine %s: %v", path, err)
		return
	}
	warmUp(t, path)
}

// WriteFakeEngineIn is WriteFakeEngine for a fixture confined to root: the
// write resolves name inside root, so a symlink cannot redirect it.
func WriteFakeEngineIn(t testing.TB, root *os.Root, name, script string) {
	t.Helper()
	path := filepath.Join(root.Name(), name)
	guarded, ok := warmUpGuarded(t, path, WithCodexVersion(script))
	if !ok {
		return
	}
	if err := execproc.WriteExecutableIn(root, name, guarded, 0o700); err != nil {
		t.Fatalf("write fake engine %s: %v", path, err)
		return
	}
	warmUp(t, path)
}

func warmUpGuarded(t testing.TB, path, script string) ([]byte, bool) {
	t.Helper()
	shebang, body, ok := strings.Cut(script, "\n")
	if !ok || shebang != "#!/bin/sh" {
		t.Fatalf("fake engine %s must start with a #!/bin/sh line so the warm-up guard can precede its body", path)
		return nil, false
	}
	return []byte(shebang + "\n[ -z \"${" + fakeEngineWarmUpEnv + ":-}\" ] || exit 0\n" + body), true
}

func warmUp(t testing.TB, path string) {
	t.Helper()
	cmd := exec.Command(path)
	cmd.Env = append(os.Environ(), fakeEngineWarmUpEnv+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("warm up fake engine %s: %v: %s", path, err, out)
	}
}
