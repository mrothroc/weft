package maintenance_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
)

func censusCauseText(err error) string {
	var cause *os.PathError
	if errors.As(err, &cause) && strings.HasPrefix(cause.Op, "census/") {
		return cause.Error()
	}
	return ""
}

func TestCensusCauseText(t *testing.T) {
	cause := &os.PathError{Op: "census/test", Path: "<redacted>", Err: errors.New("branch=test pid=123")}
	if got := censusCauseText(fmt.Errorf("wrapped: %w", cause)); got != cause.Error() {
		t.Fatalf("census cause text lost: got %q want %q", got, cause.Error())
	}
	for _, err := range []error{nil, errors.New("plain"), &os.PathError{Op: "open", Path: "/private/secret", Err: os.ErrPermission}} {
		if got := censusCauseText(err); got != "" {
			t.Fatalf("non-census cause exposed: %q", got)
		}
	}
}

func TestCensusCauseTextNativeFork(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("census cause: native fork-without-exec observation requires Darwin")
	}
	table, err := procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Skipf("census cause: native table unavailable: %v", err)
	}
	var self procidentity.NativeProcess
	for _, row := range table.Processes {
		if row.Process.PID == os.Getpid() {
			self = row
		}
	}
	if self.Process.PID == 0 || self.ReadError != nil {
		t.Skipf("census cause: native coordinator observation unavailable: %v", self.ReadError)
	}
	// Reuse the native child's ready/stdin/Wait protocol. Bash's background
	// subshell forks but never execs; the parent joins it after stdin EOF.
	const script = `( IFS= read -r census_cause_line; status=$?; case "$status" in 0|1) exit 0 ;; *) printf 'fork fixture read failed: status=%s\n' "$status" >&2; exit "$status" ;; esac ) <&0 & child=$!; printf 'ready\n'; wait "$child"`
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, "bash", "-c", script, "census-cause-private-argv")
	execproc.ConfigureCommand(command)
	const secret = "census-cause-private-environment-value"
	command.Env = append(command.Environ(), "CENSUS_CAUSE_PRIVATE="+secret)
	child := startCensusChild(t, command, cancel)
	t.Cleanup(func() {
		_ = child.input.Close()
		fallback := time.AfterFunc(5*time.Second, cancel)
		defer fallback.Stop()
		if detail := child.exitEvidence(); child.waitErr != nil {
			t.Error("fork fixture failed to join", detail)
		}
	})
	table, err = procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Skipf("census cause: native table unavailable: %v", err)
	}
	var fork procidentity.NativeProcess
	for _, row := range table.Processes {
		if row.Process.ParentPID == command.Process.Pid {
			if fork.Process.PID != 0 {
				t.Fatal("fork fixture has multiple children")
			}
			fork = row
		}
	}
	if fork.Process.PID == 0 || fork.Process.Zombie {
		t.Fatal("fork fixture missing or dead", fork)
	}
	if fork.ReadError == nil || !strings.Contains(fork.ReadError.Error(), "process has not executed") {
		t.Fatal("fork fixture did not retain native not-exec evidence", fork)
	}
	project, home := t.TempDir(), t.TempDir()
	for _, root := range []string{project, home} {
		if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	inventory, err := plugin.ObserveExecutableInventory(t.Context(), self.Identity.Exe, filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	request := maintenance.ProjectCensusRequest{SourceIdentity: "census-cause", ProjectRoot: project, Coordinator: self, Host: table.Host, Executables: inventory}
	err = nativeCheck(t.Context(), false, request, []procidentity.NativeProcess{fork})
	requireOwnChildRefusal(t, err, fork.Process.PID)
	text := censusCauseText(err)
	for _, field := range []string{"branch=", "pid=" + strconv.Itoa(fork.Process.PID), "birth=" + fork.Process.Birth, "ppid=" + strconv.Itoa(fork.Process.ParentPID), "group=" + strconv.Itoa(fork.Process.Group), "uid_class=same"} {
		if !strings.Contains(text, field) {
			t.Fatalf("native census cause field missing: %q in %q", field, text)
		}
	}
	for _, private := range []string{script, "census-cause-private-argv", secret, command.Path, fork.Identity.Exe, fork.Argv0} {
		if private != "" && strings.Contains(text, private) {
			t.Fatalf("native census cause exposed private process data: %q", text)
		}
	}
}
