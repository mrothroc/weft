package taskcoord

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestAdhocReferenceAdapterSignedWire(t *testing.T) {
	a, _ := transportFixture(t)
	a.Scope = daemonproto.AdhocEffectScope{Audience: "plugin", ProviderNamespace: "namespace", StoreID: a.Binding.StoreID, ProviderPartition: "partition", TaskRef: a.Grant.TaskRef, TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: a.Grant.SourceRoot}
	keys, err := a.Authority.ReferenceKeys(t.Context(), "plugin")
	if err != nil {
		t.Fatal(err)
	}
	var original daemonproto.AdhocEffectParams
	a.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if strings.Contains(string(raw), a.Grant.Run.Lease.Token) {
			t.Fatal("lease bearer crossed provider wire")
		}
		p, e := daemonproto.DecodeAdhocEffectRequest(method, raw)
		if e != nil {
			return nil, e
		}
		v, e := daemonproto.AuthenticateAdhocEffectReference(p, daemonproto.AdhocEffectTrust{Scope: a.Scope, Keys: keys})
		if e != nil {
			return nil, e
		}
		if method != daemonproto.MethodTaskAdhocInspect {
			if e = v.FirstUseAt(time.Now().UTC(), 0); e != nil {
				return nil, e
			}
			original = p
		} else if original.Reference.Signature != p.Reference.Signature {
			t.Fatal("inspect reminted the historical reference")
		}
		r, e := daemonproto.NewAdhocEffectReceipt(p, "reserved", "")
		if e != nil {
			return nil, e
		}
		return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Historical: method == daemonproto.MethodTaskAdhocInspect, Receipt: r})
	}
	p, err := a.Request("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Execute(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err = a.Authority.Fence(t.Context(), a.Grant); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Inspect(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}
