package conformancetest

import (
	"embed"
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

//go:embed testdata/outside_decision/*.json
var outsideDecisionVectors embed.FS

// RunOutsideDecisionWire certifies the public ABI and canonical vectors from an
// out-of-tree provider module. It is codec conformance, not native authority or
// scheduler integration certification. RunOutsideDecisionBoundary adds the real
// provider request/response boundary; native race drivers remain provider-owned.
func RunOutsideDecisionWire(t *testing.T) {
	t.Helper()
	for _, method := range daemonproto.OutsideDecisionMethods() {
		t.Run(method, func(t *testing.T) {
			request, result := outsideDecisionVector(t, method)
			q, err := daemonproto.DecodeOutsideDecisionRequest(method, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = daemonproto.DecodeOutsideDecisionResponse(q, result); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// OutsideDecisionBoundary prepares each method's genuine native fixture before
// returning its request and transport. Implementations must obtain real admitted
// authority and context tokens, rather than submit the literal codec vectors.
type OutsideDecisionBoundary func(*testing.T, string) (json.RawMessage, func([]byte) (json.RawMessage, error))

func RunOutsideDecisionBoundary(t *testing.T, fixture OutsideDecisionBoundary) {
	t.Helper()
	if fixture == nil {
		t.Fatal("outside decision native fixture required")
	}
	for _, method := range daemonproto.OutsideDecisionMethods() {
		t.Run(method, func(t *testing.T) {
			raw, invoke := fixture(t, method)
			if invoke == nil {
				t.Fatal("outside decision transport required")
			}
			q, err := daemonproto.DecodeOutsideDecisionRequest(method, raw)
			if err != nil {
				t.Fatal(err)
			}
			response, err := invoke(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = daemonproto.DecodeOutsideDecisionResponse(q, response); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func outsideDecisionVector(t *testing.T, method string) (json.RawMessage, json.RawMessage) {
	t.Helper()
	name := strings.TrimPrefix(method, "outside_decision_")
	q, err := outsideDecisionVectors.ReadFile("testdata/outside_decision/" + name + "_request.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := outsideDecisionVectors.ReadFile("testdata/outside_decision/" + name + "_response.json")
	if err != nil {
		t.Fatal(err)
	}
	return q, r
}
