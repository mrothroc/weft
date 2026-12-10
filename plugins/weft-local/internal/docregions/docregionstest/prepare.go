// Package docregionstest holds test-support helpers for the docregions
// packages. It deliberately does not import docregions: the helpers are used
// from inside that package's own tests, and an import would create a cycle.
package docregionstest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

const (
	// shebang is the interpreter every docregions test fixture uses. The
	// helper refuses any body that does not start with it, because the guard
	// line is only valid inside a /bin/sh script.
	shebang = "#!/bin/sh\n"

	// guardVar names the environment variable the guard looks for. docregions
	// runs generators with stableEnvironment and ReplaceEnv, so this variable
	// can never be present during a real verify: the guard line is inert for
	// the code under test and only the helper's warm-up exec can trigger it.
	guardVar = "WEFT_FIXTURE_PREPARE"

	// guardLine makes the shell create the marker file and exit before the
	// fixture body runs. The helper's warm-up exec sets guardVar to a marker
	// under the test's temp dir; the marker's existence afterwards is proof the
	// exec actually reached the script.
	guardLine = `[ -n "${WEFT_FIXTURE_PREPARE:-}" ] && { : > "$WEFT_FIXTURE_PREPARE"; exit 0; }
`

	// ErrNotShellScript reports a body that is not a /bin/sh script.
	ErrNotShellScript = `fixture body must start with "#!/bin/sh"`
)

// WriteGenerator writes an executable docregions generator fixture and
// prepares it for execution.
//
// Body must begin with "#!/bin/sh\n" and is otherwise used verbatim; a guard
// line is inserted immediately after the shebang. Preparation runs the script
// once OUTSIDE any timed generator run, with guardVar set, so the operating
// system's one-time assessment of a newly created executable (a measurable cost
// on macOS, and one that grows under load) is paid before the generator's
// wall-clock timeout starts. The guard makes that exec exit before the body, so
// fixtures with side effects are unchanged by being prepared.
//
// The helper fails the test unless the marker file exists afterwards, so a
// preparation that did not really execute the script cannot pass silently. See
// docregions' stableEnvironment/ReplaceEnv: generators never see guardVar, so
// the guard is unreachable from the code under test.
func WriteGenerator(t testing.TB, dir, path, body string) string {
	t.Helper()
	abs, err := writeGenerator(dir, path, body)
	if err != nil {
		t.Fatalf("WriteGenerator: %v", err)
	}
	marker := filepath.Join(t.TempDir(), "prepare.marker")
	if err := prepareExec(abs, marker); err != nil {
		t.Fatalf("WriteGenerator: %v", err)
	}
	return abs
}

// writeGenerator writes the guarded fixture without executing it. It is the
// error-returning seam behind WriteGenerator, so the shebang refusal is
// assertable without a test failure.
func writeGenerator(dir, path, body string) (string, error) {
	if !strings.HasPrefix(body, shebang) {
		return "", fmt.Errorf("%s: %s (got %q)", path, ErrNotShellScript, firstLine(body))
	}
	guarded := shebang + guardLine + strings.TrimPrefix(body, shebang)
	abs := filepath.Join(dir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", err
	}
	if err := execproc.WriteExecutable(abs, []byte(guarded), 0o755); err != nil {
		return "", err
	}
	return abs, nil
}

// prepareExec runs the guarded fixture once so the OS pays the first-exec
// assessment, and returns an error unless the guard created the marker. The
// marker check is what distinguishes "this exec reached the script" from "this
// exec failed for an unrelated reason" — or from a fixture that has no guard
// at all and simply ran its body.
func prepareExec(path, marker string) error {
	cmd := exec.Command(path) // #nosec G204 -- path is the fixture the helper wrote under the caller's temp dir.
	cmd.Env = append(os.Environ(), guardVar+"="+marker)
	cmd.Dir = filepath.Dir(path)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("prepare exec %s: %w: %s", path, err, strings.TrimSpace(string(output)))
	}
	if _, err := os.Stat(marker); err != nil {
		return fmt.Errorf("prepare exec %s: prepare guard did not create %s: %w", path, marker, err)
	}
	return nil
}

// firstLine returns the opening line of body for error messages.
func firstLine(body string) string {
	if idx := strings.IndexByte(body, '\n'); idx >= 0 {
		return body[:idx]
	}
	return body
}
