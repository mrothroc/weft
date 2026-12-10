package e2eutil

import (
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// makeE2EJWT creates a minimal test JWT for E2E auth tests.
func MakeE2EJWT(t *testing.T, email string, exp time.Time) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	claims := map[string]any{
		"email": email,
		"exp":   exp.Unix(),
		"sub":   "e2e-user",
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(claimsJSON)
	return header + "." + payload + ".fakesig"
}

// runCLIInDir runs the CLI with CWD set to the given directory.
func RunCLIInDir(t *testing.T, dbPath, dir string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	return RunCLIInDirWithEnv(t, dbPath, dir, nil, args...)
}

// MustRunCLIInDir returns stdout after a successful setup command in dir.
func MustRunCLIInDir(t *testing.T, dbPath, dir string, args ...string) string {
	t.Helper()
	stdout, stderr, err := RunCLIInDir(t, dbPath, dir, args...)
	RequireCommandSuccess(t, append([]string{HeadBinary(t, "MustRunCLIInDir")}, args...), stdout, stderr, err)
	return stdout
}

// runCLIInDirWithEnv runs the CLI with CWD and additional env vars.
// HOME is set to dir for session isolation between tests.
func RunCLIInDirWithEnv(t *testing.T, dbPath, dir string, extraEnv []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	MarkProjectInitialized(t, dir)
	cmd := exec.Command(HeadBinary(t, "RunCLIInDirWithEnv"), args...)
	cmd.Dir = dir
	defaults := []string{"WEFT_RUNTIME_DIR=" + PrivateRuntimeRoot(t)}
	cmd.Env = BuildTestEnv(dir, dbPath, append(defaults, extraEnv...)...)

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}
