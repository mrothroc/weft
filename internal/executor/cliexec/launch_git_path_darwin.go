package cliexec

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func classifyLaunchNamespace(path string) error {
	var fs unix.Statfs_t
	if err := unix.Statfs(filepath.Dir(path), &fs); err != nil {
		if os.IsNotExist(err) || err == unix.ENOTDIR {
			return nil
		}
		return err
	}
	return classifyLaunchFilesystem(0, strings.TrimRight(string(fs.Fstypename[:]), "\x00"), filepath.Base(path), strconv.Itoa(os.Getpid()))
}
