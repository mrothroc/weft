package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const expectedUsage = "usage: verify-generated-drift (--check|--registered) <repo-root> | <repo-root> <pathspec>... | --selftest [<repo-root>]"

func malformedArguments(registeredTool bool) [][]string {
	args := [][]string{nil, {"root"}, {"--unknown"}, {"--unknown", "path"}, {"", "path"}, {"root", ""}, {"root", "path", ""}, {"--selftest", "root", "extra"}, {"--selftest", ""}, {"--registered"}, {"--registered", ""}}
	if registeredTool {
		return append(args, []string{"--registered", "root"}, []string{"--registered", "root", "tool", "extra"}, []string{"--registered", "", "tool"}, []string{"--registered", "root", ""})
	}
	return append(args, []string{"--registered", "root", "extra"}, []string{"--check"}, []string{"--check", ""}, []string{"--check", "root", "extra"})
}

func assertArgumentsError(t *testing.T, args []string, rc int, output string) {
	t.Helper()
	want := "ERROR: verify-generated could not evaluate arguments: " + expectedUsage + "\n"
	if rc != 2 || output != want {
		t.Errorf("args=%q rc=%d output=%q; want rc=2 output=%q", args, rc, output, want)
	}
}

func TestEntrypointMalformedArguments(t *testing.T) {
	for _, args := range malformedArguments(true) {
		var out bytes.Buffer
		rc := entry(context.Background(), args, &out)
		assertArgumentsError(t, args, rc, out.String())
	}
}

func TestWrapperMalformedArgumentsAgreeWithHelper(t *testing.T) {
	// A malformed invocation must be rejected before a helper build or root lookup.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\necho unexpected-helper-build >&2\nexit 99\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range malformedArguments(false) {
		cmd := exec.Command("bash", append([]string{"../../internal/scripts/verify-generated-drift"}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		output, err := cmd.CombinedOutput()
		rc := 0
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				rc = exit.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		assertArgumentsError(t, args, rc, string(output))
		if strings.Contains(string(output), "unexpected-helper-build") {
			t.Error("malformed arguments attempted a build")
		}
	}
}

func TestWrapperCheckForwardsRegisteredArguments(t *testing.T) {
	bin := t.TempDir()
	shim := `#!/bin/sh
while [ "$1" != "-o" ]; do shift; done
shift
cat > "$1" <<'END'
#!/bin/sh
printf '%s\n' "$@"
END
chmod +x "$1"
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(shim), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "../../internal/scripts/verify-generated-drift", "--check", "fixture-root")
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, err := cmd.CombinedOutput()
	args := strings.Split(strings.TrimSpace(string(output)), "\n")
	if err != nil || len(args) != 3 || args[0] != "--registered" || args[1] != "fixture-root" || filepath.Base(args[2]) != "docregions" {
		t.Fatalf("--check argv = %q, err = %v", output, err)
	}
}
