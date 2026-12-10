package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/internal/plugin"
)

func TestDispatchFailureOwner(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport *fakeTransport
		code      int
	}{
		{"protocol", &fakeTransport{resp: &plugin.Response{Error: &plugin.ProtocolError{Code: "unauthorized", Message: "denied"}}}, 1},
		{"transport", &fakeTransport{err: errors.New("offline")}, 1},
		{"control", &fakeTransport{resp: &plugin.Response{Result: json.RawMessage(`{"_weft_cli":{"exit_code":7,"error":"denied","stdout":"original"}}`)}}, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bt := testTool(bareSchema(), tc.transport)
			var out, stderr bytes.Buffer
			err := dispatch(context.Background(), bt, nil, &out, &stderr)
			var owner interface{ PluginOwner() string }
			var coded interface{ ExitCode() int }
			if !errors.As(err, &owner) || owner.PluginOwner() != "owner" || !errors.As(err, &coded) || coded.ExitCode() != tc.code {
				t.Fatalf("owner/exit missing: %v", err)
			}
			if tc.name == "control" && out.String() != "original" {
				t.Fatalf("stdout changed: %q", out.String())
			}
		})
	}
	bt := testTool(bareSchema(), &fakeTransport{resp: &plugin.Response{Result: json.RawMessage(`{"message":"unauthorized"}`)}})
	var out, stderr bytes.Buffer
	if err := dispatch(context.Background(), bt, nil, &out, &stderr); err != nil || stderr.Len() != 0 {
		t.Fatalf("payload substring became error: %v %s", err, stderr.String())
	}
}
