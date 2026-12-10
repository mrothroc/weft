//go:build !darwin && !linux

package logsink

import "os"

func captureIdentity(*os.File) (fileIdentity, error) {
	return fileIdentity{}, &CaptureFileIdentityError{}
}
func openReadNoFollow(string) (*os.File, error) { return nil, &CaptureFileIdentityError{} }
