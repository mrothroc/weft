package conformancetest

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

//go:embed testdata/guarded_enqueue.json
var guardedEnqueueVector []byte

func TestCheckGuardedEnqueueAcceptance(t *testing.T) {
	var vector struct{ Request, Result json.RawMessage }
	if err := json.Unmarshal(guardedEnqueueVector, &vector); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []string{"", "request-unknown", "result-unknown", "namespace", "receipt", "provider-refusal"} {
		t.Run(fault, func(t *testing.T) {
			request := append(json.RawMessage(nil), vector.Request...)
			result := append(json.RawMessage(nil), vector.Result...)
			unknown := func(raw []byte) json.RawMessage {
				raw = bytes.TrimSpace(raw)
				return append(append([]byte{}, raw[:len(raw)-1]...), []byte(`,"unknown":true}`)...)
			}
			switch fault {
			case "request-unknown":
				request = unknown(request)
			case "result-unknown":
				result = unknown(result)
			case "namespace":
				result = bytes.ReplaceAll(result, []byte(`"ledger"`), []byte(`"foreign"`))
			case "receipt":
				result = bytes.ReplaceAll(result, []byte(`"acceptance"`), []byte(`"foreign"`))
			}
			calls := 0
			refusal := daemonproto.RetiredDispatchMutation()
			accepted, err := CheckGuardedEnqueueAcceptance(t.Context(), request, func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				calls++
				if ctx != t.Context() || method != daemonproto.MethodEnqueue || !bytes.Equal(raw, request) {
					t.Fatal("original invocation changed")
				}
				if fault == "provider-refusal" {
					return nil, refusal
				}
				return result, nil
			})
			if fault == "" {
				if err != nil || calls != 1 || accepted.LifecycleReceipt == nil {
					t.Fatalf("acceptance=%+v calls=%d error=%v", accepted, calls, err)
				}
				return
			}
			if err == nil {
				t.Fatal("invalid acceptance admitted")
			}
			if fault == "request-unknown" && calls != 0 {
				t.Fatal("invalid request reached provider")
			}
			if fault == "request-unknown" || fault == "result-unknown" {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams || pe.ErrorKind() != "strict_json_upgrade_required" {
					t.Fatalf("untyped strict refusal: %v", err)
				}
			}
			if fault == "provider-refusal" && err != refusal {
				t.Fatal("provider error replaced")
			}
		})
	}
}
