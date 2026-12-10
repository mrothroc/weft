//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCaptureEIORetryRejectsChangedKernelEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*unix.KinfoProc)
	}{
		{"birth", func(kp *unix.KinfoProc) { kp.Proc.P_starttime.Usec++ }},
		{"pid", func(kp *unix.KinfoProc) { kp.Proc.P_pid++ }},
		{"parent", func(kp *unix.KinfoProc) { kp.Eproc.Ppid++ }},
		{"group", func(kp *unix.KinfoProc) { kp.Eproc.Pgid++ }},
		{"uid", func(kp *unix.KinfoProc) { kp.Eproc.Ucred.Uid++ }},
		{"privilege", func(kp *unix.KinfoProc) { kp.Proc.P_flag |= darwinSUGID }},
	} {
		for _, duringRead := range []bool{false, true} {
			t.Run(tc.name+"/"+map[bool]string{false: "retry", true: "read"}[duringRead], func(t *testing.T) {
				kp := fixtureKinfo(2, darwinEXEC)
				kp.Eproc.Ucred.Uid = 501
				reader := fixtureReader(kp)
				calls := 0
				reader.args = func(int) ([]byte, error) {
					calls++
					if calls == 1 {
						if duringRead {
							tc.change(kp)
						}
						return nil, unix.EIO
					}
					return []byte("\x01\x00\x00\x00/bin/child\x00"), nil
				}
				events := &fixtureEvents{wait: func(context.Context, bool) error { return nil }}
				_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) {
					if !duringRead {
						tc.change(kp)
					}
					return events, nil
				})
				if err == nil || errors.Is(err, ErrProcessGone) {
					t.Fatalf("changed evidence accepted: %v", err)
				}
			})
		}
	}
}
