//go:build unix

package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/sqliteguard"
)

// The command's own deadline is a typed timeout refusal, not an internal
// error; contention keeps the busy refusal even though it also wraps the
// deadline.
func TestEnableWALDeadlineRefusals(t *testing.T) {
	deadline := fmt.Errorf("wal check: %w", context.DeadlineExceeded)
	for name, tc := range map[string]struct {
		err        error
		code, kind string
	}{
		"plain deadline":       {deadline, transport.ProtocolCodeTimeout, "adhoc_enrollment_timeout"},
		"held reservation":     {errors.Join(admissionstore.ErrEffectBusy, &sqliteguard.ReservationContentionError{Err: deadline}), "CONFLICT", "adhoc_enrollment_filesystem_busy"},
		"unclassified failure": {errors.New("disk vanished"), "INTERNAL", "adhoc_enrollment_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			public := safeEnableWALError(tc.err)
			if public.Code != tc.code || public.ErrorKind() != tc.kind {
				t.Fatalf("%s refused as %s/%s; want %s/%s", name, public.Code, public.ErrorKind(), tc.code, tc.kind)
			}
		})
	}
}
