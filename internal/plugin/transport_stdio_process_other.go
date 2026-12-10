//go:build !unix

package plugin

import (
	"os"
	"os/exec"
	"wefthq.dev/weft/internal/plugin/hostlifetime"
)

func prepareStdioProcess(cmd *exec.Cmd) (*os.File, func(), error) {
	cmd.Env = removeEnvKey(cmd.Env, hostlifetime.Env)
	return nil, func() {}, nil
}
