//go:build unix

package pluginserver

import (
	"golang.org/x/sys/unix"
	"os"
)

// Access uses real credentials. Refuse to predict exec under another identity.
func scriptExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 && os.Getuid() == os.Geteuid() && os.Getgid() == os.Getegid() && unix.Access(path, unix.X_OK) == nil
}
