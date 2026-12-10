//go:build !unix

package executor

import (
	"fmt"
	"os"
	"runtime"
)

func tryWorktreeFileLock(*os.File) (bool, error) {
	return false, fmt.Errorf("cross-process worktree serialization is unsupported on %s (weft targets darwin/linux only)", runtime.GOOS)
}
