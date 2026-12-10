//go:build !darwin && !linux

package plugin

import "os"

func sameExecutableChangeTime(_, _ os.FileInfo) bool { return false }
