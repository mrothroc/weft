package pluginserver

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestRenewalBridgeRejectsTypedNilErrors(t *testing.T) {
	t.Parallel()
	var loss *executor.LeaseLostError
	var identity *sqlite.RunIdentityRequiredError
	var protocol *transport.ProtocolError
	for _, test := range []struct {
		name string
		err  error
	}{
		{"loss", loss}, {"identity", identity}, {"protocol", protocol},
	} {
		for _, wrapped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/wrapped=%t", test.name, wrapped), func(t *testing.T) {
				err := test.err
				if wrapped {
					err = fmt.Errorf("malformed provider cause: %w", err)
				}
				for _, encode := range []struct {
					name string
					call func(error) error
				}{
					{"loss", func(err error) error { return encodeRenewalLoss("lease_loss", err) }},
					{"attempt", func(err error) error { return encodeRenewalAttemptError(t.Context(), "renewal_update", err) }},
				} {
					t.Run(encode.name, func(t *testing.T) {
						defer func() {
							if panicValue := recover(); panicValue != nil {
								t.Errorf("typed-nil provider error panicked: %v", panicValue)
							}
						}()
						result := encode.call(err)
						var wire *transport.ProtocolError
						if !errors.As(result, &wire) || wire == nil || wire.Code != daemonproto.CodeInternal {
							t.Errorf("malformed provider error must produce a non-retryable internal refusal: %T", result)
						}
					})
				}
			})
		}
	}
}
