//go:build unix

package adhoclease

import (
	"errors"
	"fmt"
	"testing"
)

type enrollmentCode int

func (c enrollmentCode) Code() int     { return int(c) }
func (c enrollmentCode) Error() string { return "coded" }

type wrappedEnrollmentCode struct{ enrollmentCode }

func (w wrappedEnrollmentCode) Unwrap() error { return w.enrollmentCode }

func TestDirectEnrollmentBusy(t *testing.T) {
	busy := enrollmentCode(5)
	hard := errors.New("SQLITE_BUSY")
	for _, e := range []error{busy, enrollmentCode(261)} {
		if !directEnrollmentBusy(e) {
			t.Errorf("rejected %v", e)
		}
	}
	for _, e := range []error{nil, hard, enrollmentCode(6), enrollmentCode(517), enrollmentCode(1), fmt.Errorf("wrap: %w", busy), wrappedEnrollmentCode{busy}, errors.Join(busy), errors.Join(busy, hard), errors.Join(hard, busy), errors.Join(busy, busy)} {
		if directEnrollmentBusy(e) {
			t.Errorf("accepted %T %v", e, e)
		}
	}
}

func TestEnrollmentReaderCallbackBusy(t *testing.T) {
	_, cfg := ownerSource(t)
	busy := enrollmentCode(5)
	initial, err := WithEnrollmentReaderStatus(t.Context(), cfg, func(bool) error { return busy })
	if initial || !errors.Is(err, busy) {
		t.Fatalf("callback status=%v err=%v", initial, err)
	}
}
