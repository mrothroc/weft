package procidentity

import (
	"errors"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/execproc"
)

// linuxIndependentImage reads a pre-exec row's /proc exe link between two
// witnesses of the same process. The first witness fixes the credentials; a
// set-id row (any real, effective, saved or filesystem UID that is not the
// row's owner) has no usable image.
func linuxIndependentImage(row NativeProcess, witness func() (execproc.ProcessIdentity, int64, string, error), readlink func() (string, error), exists func(string) error) (string, error) {
	if row.pendingExecState() == nil {
		return "", ErrProcessUnverifiable
	}
	first := true
	var credentials string
	same := func() error {
		seen, uid, creds, state := witness()
		if !errors.Is(state, ErrProcessNotExec) || errors.Is(state, ErrProcessGone) {
			return errors.Join(errors.New("the process is no longer before its first exec"), state)
		}
		if seen.PID != row.Process.PID || seen.Birth != row.Process.Birth || seen.ParentPID != row.Process.ParentPID ||
			seen.Group != row.Process.Group || uid != row.UID || !linuxSingleUID(creds, uid) {
			return errors.New("birth, topology or credentials changed since the census")
		}
		if first {
			first, credentials = false, creds
		} else if creds != credentials {
			return errors.New("credentials changed during the image read")
		}
		return nil
	}
	return bracketedImage(same, readlink, exists)
}

// linuxSingleUID reports whether the status Uid line holds uid in all four places.
func linuxSingleUID(credentials string, uid int64) bool {
	for _, line := range strings.Split(credentials, "\n") {
		name, values, _ := strings.Cut(line, ":")
		if name != "Uid" {
			continue
		}
		fields := strings.Fields(values)
		if len(fields) != 4 {
			return false
		}
		for _, field := range fields {
			if field != strconv.FormatInt(uid, 10) {
				return false
			}
		}
		return true
	}
	return false
}
