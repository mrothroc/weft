package daemonproto

import (
	"encoding/json"
	"fmt"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

var DecodeParams = daemonproto.DecodeParams
var DecodeDaemonResponse = daemonproto.DecodeDaemonResponse

// MarshalResult marshals a daemon-method result value to its wire form. A
// marshal failure returns an INTERNAL protocol error whose message is
// "marshal <what> result: <err>" (same `what` convention as DecodeParams).
func MarshalResult(v any, what string) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, daemonproto.Error(CodeInternal, fmt.Sprintf("marshal %s result: %v", what, err))
	}
	return raw, nil
}
