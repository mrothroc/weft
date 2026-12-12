package processtest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/testutil/gotestenv"
)

// buildExecutionCredentialBinary builds target with the owned go command. The
// optional extra build flags (for example a -ldflags version pin) are placed
// before the package argument; callers that pass none keep the default build.
func buildExecutionCredentialBinary(t *testing.T, root, target string, extraBuildFlags ...string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "fixture")
	args := append([]string{"build", "-o", binary}, extraBuildFlags...)
	args = append(args, target)
	command := cliartifact.OwnedGoCommand(t, nil, args...)
	command.Dir = root
	command.Env = gotestenv.NoTelemetry(t, os.Environ(), os.Getenv("HOME"), cliartifact.OwnedGoFactory(t))
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", target, err, out)
	}
	if e2ehost.IsHostTarget(target) {
		if err := e2ehost.VerifyBinary(binary); err != nil {
			t.Fatal(err)
		}
	}
	return binary
}

func runExecutionHost(t *testing.T, binary, root string, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir = root
	command.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	return stdout.String(), stderr.String(), err
}
