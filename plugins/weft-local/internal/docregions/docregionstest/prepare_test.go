package docregionstest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A fixture whose body has an observable side effect, so a warm-up exec that
// ran the body is detectable. The body prints the document body a generator
// would emit, and appends to sideEffect.
func bodyWithSideEffect(sideEffect string) string {
	return fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' >> %q\nprintf 'BODY\\n'\n", sideEffect)
}

// TestWriteGeneratorBodyStillRuns pins the primary contract: the guarded
// fixture behaves exactly like the original script when a generator runs it.
func TestWriteGeneratorBodyStillRuns(t *testing.T) {
	dir := t.TempDir()
	path := WriteGenerator(t, dir, "tools/gen.sh", "#!/bin/sh\nprintf 'BODY\\n'\n")
	out, err := exec.Command(path).Output()
	if err != nil {
		t.Fatalf("run fixture: %v", err)
	}
	if string(out) != "BODY\n" {
		t.Fatalf("stdout = %q, want %q", out, "BODY\n")
	}
}

// TestWriteGeneratorPrepareDoesNotRunTheBody pins the guard's whole reason for
// existing: the warm-up exec pays the first-exec assessment without performing
// the generator's work, so fixtures with side effects (counters, state files,
// nondeterminism, sleeps) are unchanged by being prepared.
func TestWriteGeneratorPrepareDoesNotRunTheBody(t *testing.T) {
	dir := t.TempDir()
	sideEffect := filepath.Join(dir, "side-effect")
	WriteGenerator(t, dir, "tools/gen.sh", bodyWithSideEffect(sideEffect))
	if _, err := os.Stat(sideEffect); !os.IsNotExist(err) {
		t.Fatalf("prepare exec ran the fixture body (side-effect file stat: %v)", err)
	}
}

// TestWriteGeneratorInsertsGuardAfterShebang pins the line the guard must sit
// on: immediately after the shebang, so the body is untouched and the shell
// reaches the guard before anything else.
func TestWriteGeneratorInsertsGuardAfterShebang(t *testing.T) {
	dir := t.TempDir()
	body := bodyWithSideEffect(filepath.Join(dir, "side-effect"))
	WriteGenerator(t, dir, "tools/gen.sh", body)
	written, err := os.ReadFile(filepath.Join(dir, "tools", "gen.sh"))
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := shebang + guardLine
	if !strings.HasPrefix(string(written), wantPrefix) {
		t.Fatalf("fixture = %q, want it to start with %q", written, wantPrefix)
	}
	if got := strings.TrimPrefix(string(written), wantPrefix); got != strings.TrimPrefix(body, shebang) {
		t.Fatalf("guard insertion altered the body: %q", got)
	}
}

// TestWriteGeneratorRefusesNonShellBody proves the shebang check is enforced
// through the error-returning seam rather than t.Fatalf, so it is assertable
// here — and that a refused body leaves nothing behind.
func TestWriteGeneratorRefusesNonShellBody(t *testing.T) {
	dir := t.TempDir()
	_, err := writeGenerator(dir, "tools/gen.sh", "#!/usr/bin/env bash\nprintf 'BODY\\n'\n")
	if err == nil {
		t.Fatal("writeGenerator accepted a body that is not a /bin/sh script")
	}
	if !strings.Contains(err.Error(), "#!/bin/sh") {
		t.Fatalf("refusal does not name the required shebang: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "tools", "gen.sh")); !os.IsNotExist(statErr) {
		t.Fatalf("writeGenerator wrote a file it then refused (stat: %v)", statErr)
	}
}

// TestPrepareExecFailsWhenTheGuardDidNotFire proves the marker check is
// load-bearing: a fixture shaped like the one the helper used to write (no
// guard) executes its body during preparation and never creates the marker, so
// the warm-up must report that rather than pass silently.
func TestPrepareExecFailsWhenTheGuardDidNotFire(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unguarded.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := prepareExec(path, filepath.Join(dir, "prepare.marker"))
	if err == nil {
		t.Fatal("prepareExec accepted a fixture whose guard never created the marker")
	}
	if !strings.Contains(err.Error(), "prepare guard") {
		t.Fatalf("failure does not explain the missing guard: %v", err)
	}
}

// TestPrepareExecReportsTheMarker is the positive control for the test above:
// the helper's own fixture DOES create the marker.
func TestPrepareExecReportsTheMarker(t *testing.T) {
	dir := t.TempDir()
	path := WriteGenerator(t, dir, "tools/gen.sh", "#!/bin/sh\nprintf 'BODY\\n'\n")
	marker := filepath.Join(dir, "prepare.marker")
	if err := prepareExec(path, marker); err != nil {
		t.Fatalf("prepareExec: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("guard did not create the marker: %v", err)
	}
}
