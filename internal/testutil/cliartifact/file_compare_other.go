//go:build !linux

package cliartifact

import "os"

func mapLiveFile(*os.File, int) []byte { return nil }
func unmapLiveFile([]byte)             {}

func equalLiveBytes([]byte, []byte) (bool, error) {
	return false, unsupported("live file mapping unavailable")
}

func openSourceChild(*os.File, string) (*os.File, error) {
	return nil, unsupported("directory-relative source open unavailable")
}

func (*sourceByteFile) compareView(*os.File, string) (bool, bool, error) {
	return false, false, nil
}
