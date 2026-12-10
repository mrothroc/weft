//go:build unix

package plugin

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"wefthq.dev/weft/internal/plugin/hostlifetime"
)

func TestStdioProcessLifetimeOffsetAndOwnership(t *testing.T) {
	spareReader, spareWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = spareReader.Close(); _ = spareWriter.Close() }()
	cmd := exec.Command("unused")
	cmd.ExtraFiles = []*os.File{spareReader}
	cmd.SysProcAttr = &syscall.SysProcAttr{Noctty: true}
	cmd.Env = []string{hostlifetime.Env + "=999", "PRESERVED=1"}
	writer, afterStart, err := prepareStdioProcess(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if !cmd.SysProcAttr.Setpgid || cmd.SysProcAttr.Pgid != 0 || !cmd.SysProcAttr.Noctty {
		t.Fatalf("launch attributes=%+v", cmd.SysProcAttr)
	}
	if len(cmd.ExtraFiles) != 2 || cmd.ExtraFiles[0] != spareReader {
		t.Fatal("existing ExtraFiles changed")
	}
	if got := strings.Join(cmd.Env, " "); got != "PRESERVED=1 "+hostlifetime.Env+"=4" {
		t.Fatalf("boot descriptor=%s", got)
	}
	childReader := cmd.ExtraFiles[1]
	afterStart()
	if len(cmd.ExtraFiles) != 1 {
		t.Fatal("closed child reader retained in command")
	}
	if _, err := childReader.Stat(); err == nil {
		t.Fatal("host retained the child reader")
	}
	if _, err := spareReader.Stat(); err != nil {
		t.Fatal("existing ExtraFile was closed")
	}
}

func TestStdioFailedStartReleasesLifetime(t *testing.T) {
	tr := NewStdioTransport("/nonexistent/weft-lifetime-fixture")
	if err := tr.Start(); err == nil {
		t.Fatal("missing binary started")
	}
	if tr.lifetime == nil {
		t.Fatal("failed Start did not exercise lifetime setup")
	}
	if _, err := tr.lifetime.Stat(); err == nil {
		t.Fatal("failed Start retained lifetime writer")
	}
	if len(tr.cmd.ExtraFiles) != 0 {
		t.Fatal("failed Start retained child reader")
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStdioLifetimeWriterDoesNotReachAnotherChild(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if value := os.Getenv("GO_WEFT_INSPECT_LIFETIME_WRITER"); value != "" {
		fd, err := strconv.Atoi(value)
		if err != nil {
			t.Fatal(err)
		}
		var stat syscall.Stat_t
		if err := syscall.Fstat(fd, &stat); err == nil && stat.Mode&syscall.S_IFMT == syscall.S_IFIFO {
			t.Fatal("host-only lifetime writer leaked into exec")
		}
		return
	}
	cmd := exec.Command(exe)
	writer, afterStart, err := prepareStdioProcess(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer afterStart()
	defer func() { _ = writer.Close() }()
	unrelated := exec.Command(exe, "-test.run=^TestStdioLifetimeWriterDoesNotReachAnotherChild$")
	unrelated.Env = append(os.Environ(), "GO_WEFT_INSPECT_LIFETIME_WRITER="+fmt.Sprint(writer.Fd()))
	if out, err := unrelated.CombinedOutput(); err != nil {
		t.Fatalf("unrelated exec: %v %s", err, out)
	}
}
