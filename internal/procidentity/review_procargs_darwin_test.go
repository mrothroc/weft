//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// emptyExecutableArgs is a well-formed kern.procargs2 block whose executable
// path is empty, as a process caught mid-exec returns it.
var emptyExecutableArgs = []byte("\x01\x00\x00\x00\x00/bin/sh\x00")

// TestCaptureDarwinEmptyExecutableIsBoundedUncertainty pins that bounded
// Capture re-reads an empty executable path like EINVAL in the exec window.
func TestCaptureDarwinEmptyExecutableIsBoundedUncertainty(t *testing.T) {
	for _, empties := range []int{1, 2} {
		t.Run(fmt.Sprint(empties), func(t *testing.T) {
			reader := unavailableReader()
			reads := 0
			reader.args = func(int) ([]byte, error) {
				reads++
				if reads <= empties {
					return emptyExecutableArgs, nil
				}
				return []byte("\x01\x00\x00\x00/bin/ready\x00"), nil
			}
			events := &fixtureEvents{wait: func(context.Context, bool) error { return nil }}
			id, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
			if err != nil || id.Exe != "/bin/ready" || reads != empties+1 {
				t.Fatalf("empty executable path was not bounded uncertainty: id=%+v err=%v reads=%d", id, err, reads)
			}
		})
	}
}

// TestCaptureDarwinEmptyExecutableExhaustion pins that an executable path that
// stays empty ends, at the same attempt ceiling, in the typed fatal error.
func TestCaptureDarwinEmptyExecutableExhaustion(t *testing.T) {
	reader := unavailableReader()
	reads := 0
	reader.args = func(int) ([]byte, error) { reads++; return emptyExecutableArgs, nil }
	events := &fixtureEvents{wait: func(context.Context, bool) error { return nil }}
	_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
	if reads != darwinArgsAttempts {
		t.Fatalf("argv ceiling: got %d attempts, want %d (error=%v)", reads, darwinArgsAttempts, err)
	}
	if !errors.Is(err, ErrReadError) || !errors.Is(err, ErrProcessArgsUnavailable) || !errors.Is(err, errEmptyExecutable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || !events.closed {
		t.Fatalf("exhaustion must be fatal with class/cause retained: %v closed=%v", err, events.closed)
	}
}
