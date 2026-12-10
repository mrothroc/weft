package procidentity

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestCensusListOnlyClassifiesPermittedWholeTableErrors(t *testing.T) {
	for _, cause := range []error{syscall.EIO, syscall.EINTR, syscall.EAGAIN, syscall.EPERM, syscall.ESRCH, context.DeadlineExceeded, errors.Join(syscall.EIO, ErrProcessUnverifiable)} {
		want := cause == syscall.EIO || cause == syscall.EINTR || cause == syscall.EAGAIN
		for _, listErr := range []error{cause, fmt.Errorf("list unavailable: %w", cause)} {
			_, err := linuxCensus(t.Context(), func() ([]int, error) { return nil, listErr }, nil, nil, nil)
			if execproc.IsCensusSnapshotUnavailable(err) != want || !errors.Is(err, cause) {
				t.Fatalf("wrong list classification: %v", err)
			}
		}
	}
	for _, cause := range []error{syscall.EIO, syscall.EINTR, syscall.EAGAIN} {
		row := censusReadError(42, cause, func(int) error { return nil })
		if execproc.IsCensusSnapshotUnavailable(row) || !errors.Is(row, ErrProcessUnverifiable) {
			t.Fatalf("unverifiable row became recoverable: %v", row)
		}
		_, err := linuxCensus(t.Context(), func() ([]int, error) { return []int{42}, nil }, nil, func() (int64, error) { return 0, cause }, nil)
		if execproc.IsCensusSnapshotUnavailable(err) {
			t.Fatalf("boot error became recoverable: %v", err)
		}
	}
}
