//go:build unix

package plugin

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"wefthq.dev/weft/internal/plugin/hostlifetime"
)

// prepareStdioProcess preserves parentage while excluding foreground job-control
// signals. The lifetime writer belongs only to this host/transport instance.
func prepareStdioProcess(cmd *exec.Cmd) (writer *os.File, afterStart func(), err error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = 0
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	offset := len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, reader)
	cmd.Env = append(removeEnvKey(cmd.Env, hostlifetime.Env), hostlifetime.Env+"="+strconv.Itoa(3+offset))
	return writer, func() { _ = reader.Close(); cmd.ExtraFiles = cmd.ExtraFiles[:offset] }, nil
}
