package procidentity

import (
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

// This local interface lets the regression compile before the optional port exists.
type ownedSignaller interface {
	SignalOwned(context.Context, execproc.ProcessIdentity) error
}

func TestIdentityHandleSignalOrdering(t *testing.T) {
	for _, arm := range []string{"success", "replacement", "open error", "read error", "send error", "cancel after read"} {
		t.Run(arm, func(t *testing.T) {
			id := execproc.ProcessIdentity{PID: 42, Birth: "original"}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls []string
			injected := errors.New("injected native failure")
			ops := identitySignalOps{
				open: func(pid int) (int, error) {
					calls = append(calls, "open")
					if pid != id.PID {
						t.Fatalf("wrong pid: %d", pid)
					}
					if arm == "open error" {
						return -1, injected
					}
					return 77, nil
				},
				read: func(context.Context, int) (execproc.ProcessIdentity, error) {
					calls = append(calls, "read")
					if arm == "read error" {
						return id, injected
					}
					current := id
					if arm == "replacement" {
						current.Birth = "replacement"
					}
					if arm == "cancel after read" {
						cancel()
					}
					return current, nil
				},
				send: func(fd int) error {
					calls = append(calls, "send")
					if fd != 77 {
						t.Fatalf("signal retargeted handle: %d", fd)
					}
					if arm == "send error" {
						return injected
					}
					return nil
				},
				close: func(fd int) error {
					calls = append(calls, "close")
					if fd != 77 {
						t.Fatalf("wrong close: %d", fd)
					}
					return nil
				},
			}
			err := signalWithHandle(ctx, id, ops)
			want := []string{"open", "read", "send", "close"}
			switch arm {
			case "open error":
				want = []string{"open"}
			case "replacement", "read error", "cancel after read":
				want = []string{"open", "read", "close"}
			}
			if !reflect.DeepEqual(calls, want) || (err == nil) != (arm == "success") {
				t.Fatalf("unsafe native sequence: calls=%v want=%v err=%v", calls, want, err)
			}
		})
	}
}

func signalAuditRow() ([]byte, execproc.ProcessIdentity) {
	row := make([]byte, 192)
	binary.LittleEndian.PutUint32(row[12:16], 42)
	binary.LittleEndian.PutUint64(row[120:128], 1000)
	binary.LittleEndian.PutUint64(row[128:136], 123456)
	binary.LittleEndian.PutUint32(row[168:172], 19)
	return row, execproc.ProcessIdentity{PID: 42, Birth: timefmt.Format(time.Unix(1000, 123456000))}
}

func TestAuditSignalValidatesCombinedIdentity(t *testing.T) {
	for _, arm := range []string{"success", "short", "pid", "birth", "microseconds", "version", "cancel", "native refusal"} {
		t.Run(arm, func(t *testing.T) {
			row, id := signalAuditRow()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch arm {
			case "short":
				row = row[:191]
			case "pid":
				binary.LittleEndian.PutUint32(row[12:16], 43)
			case "birth":
				id.Birth = "replacement"
			case "microseconds":
				binary.LittleEndian.PutUint64(row[128:136], 1000000)
			case "version":
				binary.LittleEndian.PutUint32(row[168:172], 0)
			}
			sends := 0
			err := signalWithAuditToken(ctx, id, func(int) ([]byte, error) {
				if arm == "cancel" {
					cancel()
				}
				return row, nil
			}, func(token *[8]uint32) error {
				sends++
				if token[5] != 42 || token[7] != 19 {
					t.Fatalf("wrong kernel identity: %v", token)
				}
				if arm == "native refusal" {
					return errors.New("stale version")
				}
				return nil
			})
			wantSends := 0
			if arm == "success" || arm == "native refusal" {
				wantSends = 1
			}
			if sends != wantSends || (err == nil) != (arm == "success") {
				t.Fatalf("identity validation: sends=%d err=%v", sends, err)
			}
		})
	}
}

func executionSignaller(t *testing.T) ownedSignaller {
	t.Helper()
	s, ok := any(ExecutionProbe{}).(ownedSignaller)
	if !ok {
		t.Fatal("ExecutionProbe lacks optional identity-bound signalling")
	}
	return s
}

func TestExecutionSignalRejectsInvalidIdentity(t *testing.T) {
	s := executionSignaller(t)
	for _, id := range []execproc.ProcessIdentity{{}, {PID: 1, Birth: "invalid"}, {PID: 42}} {
		if err := s.SignalOwned(t.Context(), id); err == nil {
			t.Fatalf("invalid signal identity accepted: %+v", id)
		}
	}
}
