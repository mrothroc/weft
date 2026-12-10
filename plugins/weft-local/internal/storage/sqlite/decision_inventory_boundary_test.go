package sqlite

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestDecisionInventoryLimitBoundary(t *testing.T) {
	f := selectionFixture(t)
	publish := publicationCandidate(t, f)
	if _, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); err != nil {
		t.Fatal(err)
	}
	if _, err := f.l.PublishDecision(f.ctx, f.s, publish, publicationPause); err != nil {
		t.Fatal(err)
	}
	native := f.s.DecisionContextStore()
	p := daemonproto.OutsideDecisionInventoryParams{Version: 1, ExpectedProviderNamespace: publish.ExpectedProviderNamespace, RepoRoot: f.s.projectRoot, Filter: "all", Limit: 1}
	out, err := native.DecisionInventory(t.Context(), p)
	if err != nil || len(out.Items) != 1 {
		t.Fatal("populated positive control", out, err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, arm := range []string{"zero", "omitted", "negative", "over-maximum"} {
		t.Run(arm, func(t *testing.T) {
			var object map[string]json.RawMessage
			if err := json.Unmarshal(raw, &object); err != nil {
				t.Fatal(err)
			}
			switch arm {
			case "zero":
				object["limit"] = json.RawMessage(`0`)
			case "omitted":
				delete(object, "limit")
			case "negative":
				object["limit"] = json.RawMessage(`-1`)
			case "over-maximum":
				object["limit"] = json.RawMessage(`1001`)
			}
			input, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			_, err = daemonproto.DecodeOutsideDecisionRequest(daemonproto.MethodOutsideDecisionInventory, input)
			var protocol *transport.ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != daemonproto.CodeInvalidParams {
				t.Fatalf("public decoder accepted invalid limit: %v", err)
			}
			// Direct storage callers do not necessarily enter through the public decoder.
			var direct daemonproto.OutsideDecisionInventoryParams
			if err = json.Unmarshal(input, &direct); err != nil {
				t.Fatal(err)
			}
			f.trace.Reset(nil)
			_, err = native.DecisionInventory(t.Context(), direct)
			if !errors.As(err, &protocol) || protocol.Code != daemonproto.CodeInvalidParams {
				t.Fatalf("storage did not refuse invalid limit: %v", err)
			}
			if len(f.trace.Statements()) != 0 {
				t.Fatal("invalid limit reached the database")
			}
		})
	}
}
