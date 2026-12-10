package e2eutil

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestNativeStreamLiteralsHaveOneHome fails when a file other than the
// generator (native_streams.go) re-types the codex native record shapes or the
// pi session header. Those literals belong to the one place that owns the
// contract, so a contract change cannot leave a hand-written fake behind. The
// guard's own test file is allow-listed because the literals are its needles.
func TestNativeStreamLiteralsHaveOneHome(t *testing.T) {
	root := FindRepoRoot()
	e2e, err := os.OpenRoot(filepath.Join(root, "test", "e2e"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e2e.Close() }()
	allowed := map[string]bool{
		"internal/e2eutil/native_streams.go":           true,
		"internal/e2eutil/native_stream_guard_test.go": true,
	}
	literals := []string{
		`"type":"thread.started"`,
		`"type":"item.completed"`,
		`"type":"turn.completed"`,
		`"Type":"session"`,
	}
	source := e2e.FS()
	var offenders []string
	err = fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || allowed[path] {
			return nil
		}
		data, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		for _, literal := range literals {
			if strings.Contains(string(data), literal) {
				offenders = append(offenders, "test/e2e/"+path+" contains "+literal)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("native engine-stream literals must live only in native_streams.go; found:\n  %s", strings.Join(offenders, "\n  "))
	}
}

// TestWriteFakeCodexNativeStreamByteIdentical proves the generator-backed
// WriteFakeCodex keeps its exact observable output on the plain and --json
// paths, including `exec resume <id>`.
func TestWriteFakeCodexNativeStreamByteIdentical(t *testing.T) {
	script := filepath.Join(t.TempDir(), "codex")
	WriteFakeCodex(t, script)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(script, args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "E2E_ENGINE_SLEEP_SECS=0"}
		cmd.Stdin = strings.NewReader(`{"id":"task-1"}`)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("run %v: %v", args, err)
		}
		return string(out)
	}
	if got, want := run("exec", "-s", "workspace-write", "-"), "simulated success for task-1\n"; got != want {
		t.Errorf("plain output = %q, want %q", got, want)
	}
	jsonWant := `{"type":"thread.started","thread_id":"fake-thread-task-1"}
{"type":"item.completed","item":{"type":"agent_message","text":"simulated success for task-1"}}
{"type":"turn.completed"}
`
	if got := run("exec", "-s", "workspace-write", "--json", "-"); got != jsonWant {
		t.Errorf("--json output = %q, want %q", got, jsonWant)
	}
	resumeWant := `{"type":"thread.started","thread_id":"thread-9"}
{"type":"item.completed","item":{"type":"agent_message","text":"simulated success for task-1"}}
{"type":"turn.completed"}
`
	if got := run("exec", "resume", "thread-9", "--json", "-"); got != resumeWant {
		t.Errorf("resume output = %q, want %q", got, resumeWant)
	}
}
