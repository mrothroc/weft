package daemonproto

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestProgressReportCodec(t *testing.T) {
	for _, tc := range []struct{ code, want string }{{"REPORT_REFUSED", "refused"}, {"REPORT_UNAVAILABLE", "unavailable"}, {"INTERNAL", "unavailable"}, {"UNKNOWN", "unavailable"}} {
		t.Run(tc.code, func(t *testing.T) {
			cause := &transport.ProtocolError{Code: tc.code, Message: "original diagnostic"}
			err := DecodeProgressReportError(context.Background(), fmt.Errorf("route: %w", cause))
			var progress *executor.ProgressReportError
			if !errors.As(err, &progress) || progress.Outcome != tc.want || !errors.Is(err, cause) {
				t.Fatalf("wire classification/cause lost: %v", err)
			}
			encoded := EncodeProgressReportError(context.Background(), err)
			var wire *transport.ProtocolError
			want := CodeReportUnavailable
			if tc.want == "refused" {
				want = CodeReportRefused
			}
			if !errors.As(encoded, &wire) || wire.Code != want {
				t.Fatalf("encoding: %v", encoded)
			}
		})
	}
	if DecodeProgressReportError(context.Background(), nil) != nil || EncodeProgressReportError(context.Background(), nil) != nil {
		t.Fatal("accepted acknowledgment failed")
	}
}
