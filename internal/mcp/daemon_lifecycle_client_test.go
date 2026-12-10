package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestLifecycleClientOriginalRequestAndResponseEcho(t *testing.T) {
	params := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: "preparation", SessionID: "session", OwnershipToken: "private-client-canary", ExpectedProviderNamespace: "namespace"}
	for _, mismatch := range []bool{false, true} {
		calls := 0
		progress := ""
		client := NewProtocolLifecycleBackend(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			calls++
			if method != daemonproto.MethodWorkSessionRelease {
				t.Fatal("wrong lifecycle method")
			}
			request, e := daemonproto.DecodeWorkSessionReleaseParams(raw)
			if e != nil {
				t.Fatal(e)
			}
			plugin.ProgressFromContext(ctx)(request.OwnershipToken)
			if mismatch {
				request.SessionID = "other"
			}
			return json.Marshal(daemonproto.WorkSessionReleaseResult{Version: 1, PreparationID: request.PreparationID, SessionID: request.SessionID, ProviderNamespace: request.ExpectedProviderNamespace, State: "released"})
		})
		ctx := plugin.WithProgress(t.Context(), func(s string) { progress += s })
		_, err := client.Release(ctx, params)
		if (err != nil) != mismatch || calls != 1 {
			t.Fatal("lifecycle response echo validation failed")
		}
		if progress == "" || strings.Contains(progress, params.OwnershipToken) {
			t.Fatal("client did not protect progress before invoke")
		}
		bad := params
		bad.PreparationID = ""
		if _, err := client.Release(ctx, bad); err == nil || calls != 1 {
			t.Fatal("invalid lifecycle request reached transport")
		}
	}
}
