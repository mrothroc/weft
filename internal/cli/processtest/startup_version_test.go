package processtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// startupVersionTestVersion pins the -X linker version for this test so a plain
// `go build` (which now falls back to the embedded module version) still
// exercises the version fast path with a known value.
const startupVersionTestVersion = "v9.9.9-startup-version-test"

func TestStartupVersionDoesNotMaterialize(t *testing.T) {
	repo, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	binary := buildExecutionCredentialBinary(t, repo, "./cmd/weft", "-ldflags", "-X wefthq.dev/weft/internal/cli.Version="+startupVersionTestVersion)
	for _, tc := range []struct {
		name                                                  string
		args                                                  []string
		project, runtime, explicit, malformed, invalidRuntime bool
	}{
		{name: "root flag", args: []string{"--version"}},
		{name: "true flag project", args: []string{"--version=true"}, project: true},
		{name: "named version", args: []string{"version"}, project: true},
		{name: "explicit cache", args: []string{"--version"}, explicit: true},
		{name: "runtime cache", args: []string{"--version"}, runtime: true},
		{name: "invalid unused runtime", args: []string{"--version"}, invalidRuntime: true},
		{name: "malformed project", args: []string{"--version"}, project: true, malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, project := t.TempDir(), t.TempDir()
			env := startupVersionEnvironment(home)
			cache := filepath.Join(home, ".weft", "cache", "bundled-plugins-v2")
			if tc.project {
				if err := os.Mkdir(filepath.Join(project, ".weft"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.malformed {
				if err := os.WriteFile(filepath.Join(project, ".weft", "config.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.explicit {
				base := filepath.Join(t.TempDir(), "absent")
				env = append(env, "WEFT_BUNDLED_PLUGIN_CACHE="+base)
				cache = base + "-v2"
			}
			if tc.runtime {
				pool := filepath.Join(t.TempDir(), "pool")
				cache = filepath.Join(pool, "cache", "bundled-plugins-v2")
				env = append(env, "WEFT_RUNTIME_DIR="+pool)
			}
			if tc.invalidRuntime {
				env = append(env, "WEFT_RUNTIME_DIR=relative-invalid-pool")
			}
			before := bootstrapCheckoutManifest(t, project)
			out := runStartupVersionHost(t, binary, project, env, tc.args...)
			if out != fmt.Sprintf("weft version %s\n", startupVersionTestVersion) {
				t.Errorf("version output: %q", out)
			}
			if _, err := os.Lstat(cache); !os.IsNotExist(err) {
				t.Errorf("version created cache %s: %v", cache, err)
			}
			if after := bootstrapCheckoutManifest(t, project); !reflect.DeepEqual(before, after) {
				t.Error("version changed project")
			}
		})
	}
	// A production host with a real bundle must still materialize for plugin list.
	// This also prevents a missing staged executable from making the cold test vacuous.
	home, project := t.TempDir(), t.TempDir()
	env := startupVersionEnvironment(home)
	runStartupVersionHost(t, binary, project, env, "plugin", "list")
	cache := filepath.Join(home, ".weft", "cache", "bundled-plugins-v2")
	markers, err := filepath.Glob(filepath.Join(cache, "*", "*", ".weft-materialized.json"))
	if err != nil || len(markers) == 0 {
		t.Fatalf("materialization positive control missing: %v %v", markers, err)
	}
	before := bootstrapCheckoutManifest(t, cache)
	runStartupVersionHost(t, binary, project, env, "--version")
	if after := bootstrapCheckoutManifest(t, cache); !reflect.DeepEqual(before, after) {
		t.Error("warm version changed cache")
	}
}

func startupVersionEnvironment(home string) []string {
	var env []string
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "WEFT_") || strings.HasPrefix(entry, "HOME=") || strings.HasPrefix(entry, "USERPROFILE=") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "HOME="+home, "USERPROFILE="+home, "WEFT_HOME="+filepath.Join(home, ".weft"), "WEFT_API_URL=")
}

func runStartupVersionHost(t *testing.T, binary, project string, env []string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = project
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("host %v: %v\n%s", args, err, out)
	}
	return string(out)
}
