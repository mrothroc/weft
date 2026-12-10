//go:build !darwin && !linux

package sqliteguard

import "os"

func sourceOwnedBy(os.FileInfo, int) bool { return false }
