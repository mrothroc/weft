package executortest

import (
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

//go:embed testdata/environmentprobe/main.go
var environmentProbeSource []byte

// Capture the compiler before tests replace PATH to exercise engine lookup.
var environmentProbeGo, environmentProbeGoErr = func() (string, error) {
	goPath, err := exec.LookPath("go")
	if err != nil {
		return "", err
	}
	return filepath.Abs(goPath)
}()

// WriteEnvironmentProbe builds a native child in a temporary directory so
// a shell cannot introduce variables when testing the literal empty case.
// The receipt lists every name and records values only for the requested keys.
func WriteEnvironmentProbe(t *testing.T, name string, valueKeys ...string) string {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("engine launch preflight supports Darwin and Linux")
	}
	if environmentProbeGoErr != nil {
		t.Fatalf("locate Go for environment probe: %v", environmentProbeGoErr)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	binary := filepath.Join(dir, name)
	for path, data := range map[string][]byte{
		source: environmentProbeSource, binary + ".keys": []byte(strings.Join(valueKeys, "\n")),
	} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	build := exec.CommandContext(t.Context(), environmentProbeGo, "build", "-o", binary, source)
	build.Dir = dir
	build.Env = []string{
		"HOME=" + dir, "TMPDIR=" + dir, "GOTMPDIR=" + dir,
		"GOCACHE=" + filepath.Join(dir, "go-cache"), "GOPATH=" + dir,
		"GOENV=off", "GO111MODULE=off", "CGO_ENABLED=0", "GO_TELEMETRY_CHILD=2",
	}
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build environment probe: %v\n%s", err, out)
	}
	warmUp(t, binary)
	return binary
}

func ReadProbeEnvironment(t *testing.T, binary, phase string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(binary + "." + phase + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got
}
