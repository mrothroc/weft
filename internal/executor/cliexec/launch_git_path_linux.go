package cliexec

import (
	"os"
	"path/filepath"
	"strconv"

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
	return classifyLaunchFilesystem(fs.Type, "", filepath.Base(path), strconv.Itoa(os.Getpid()))
}
