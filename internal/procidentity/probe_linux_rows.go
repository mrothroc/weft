package procidentity

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

func probeLinuxWith(pid int, readlink func(string) (string, error), stat func(int) ([]string, error), start func(int, []string) (time.Time, error), goneOrErr func(int, error) error) (Identity, error) {
	exe, err := readlink(fmt.Sprintf("/proc/%d/exe", pid))
	var readErr error
	if err != nil {
		readErr = fmt.Errorf("procidentity: read exe for pid %d: %w", pid, err)
		if !errors.Is(err, os.ErrNotExist) {
			return Identity{}, goneOrErr(pid, readErr)
		}
	}
	fields, err := stat(pid)
	if err != nil {
		if readErr != nil {
			err = errors.Join(readErr, err)
		}
		return Identity{}, goneOrErr(pid, err)
	}

	var kind error
	if readErr != nil {
		// The exe link can vanish during exit before the task reaches Z.
		const linuxExiting = 0x4
		switch fields[0] {
		case "Z":
			kind = ErrProcessExited
		default:
			flags, err := strconv.ParseUint(fields[6], 10, 64)
			if err != nil || flags&linuxExiting == 0 {
				return Identity{}, readErr
			}
			kind = ErrProcessExiting
		}
	}
	started, err := start(pid, fields)
	if err != nil {
		if kind == nil {
			err = goneOrErr(pid, err)
		}
		return Identity{}, err
	}
	if kind != nil {
		return Identity{}, &ProcessStateError{PID: pid, Identity: Identity{StartedAt: started}, Kind: kind, Cause: readErr}
	}
	return Identity{StartedAt: started, Exe: exe}, nil
}
