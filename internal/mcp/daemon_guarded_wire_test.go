package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// This fixture emits literal ambiguous originals through the actual transport;
// a map-built error cannot exercise authority lost during JSON normalization.
func TestGuardedErrorWireChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "guarded-error-child" {
		return
	}
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(2)
	}
	if writer.WriteFrame(plugin.InitResponse{Type: plugin.TypeInitResponse, Name: "guarded-error", Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion}) != nil {
		os.Exit(2)
	}
	for {
		raw, err := reader.ReadFrame()
		if err != nil {
			os.Exit(0)
		}
		var request plugin.Request
		if json.Unmarshal(raw, &request) != nil {
			os.Exit(2)
		}
		if request.Type == plugin.TypeShutdown {
			os.Exit(0)
		}
		params, err := hostproto.DecodeGuardedEnqueueParams(request.Params)
		if err != nil {
			os.Exit(2)
		}
		details, err := json.Marshal(daemonproto.DispatchAdmissionPolicyRefusal{ErrorKind: daemonproto.ErrorKindAdmissionPolicyRefused, Reason: "task_state_unavailable", Binding: *params.LifecycleBinding, Generation: params.LifecycleHandle.Generation, ClaimID: params.LifecycleHandle.ClaimID, AcceptanceEffectID: params.AcceptanceEffectID, RequestDigest: params.RequestDigest})
		if err != nil {
			os.Exit(2)
		}
		code := "CONFLICT"
		extra := ""
		switch request.RequestID {
		case "duplicate_kind":
			details = []byte(strings.Replace(string(details), `"error_kind":`, `"error_kind":"unknown","error_kind":`, 1))
		case "duplicate_binding":
			details = []byte(strings.Replace(string(details), `"run_id":`, `"run_id":"foreign","run_id":`, 1))
		case "alias_binding":
			details = []byte(strings.Replace(string(details), `"run_id":`, `"RUN_ID":`, 1))
		case "foreign_effect":
			details = []byte(strings.Replace(string(details), `"acceptance_effect_id":"acceptance"`, `"acceptance_effect_id":"foreign"`, 1))
		case "invalid":
			code = "INVALID_PARAMS"
			details = []byte(`{}`)
		case "ambiguous_invalid":
			code = "INVALID_PARAMS"
			details = []byte(`{"echo":"unknown","echo":"private-owner-canary"}`)
		case "duplicate_error":
			extra = `,"error":{"code":"INVALID_PARAMS","message":"private-owner-canary"}`
		}
		if _, err = fmt.Fprintf(os.Stdout, "{\"type\":\"response\",\"request_id\":%q,\"error\":{\"code\":%q,\"message\":\"private-owner-canary\",\"details\":%s}%s}\n", request.RequestID, code, details, extra); err != nil {
			os.Exit(2)
		}
	}
}

func TestProtocolGuardedSubmissionOriginalRefusal(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	tr := plugin.NewStdioTransportNamed(self, "guarded-error", "-test.run=^TestGuardedErrorWireChild$", "--", "guarded-error-child")
	tr.SetEnv("HOME", home)
	tr.SetEnv("WEFT_HOME", home)
	if err = tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err = plugin.Handshake(tr, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	for _, variant := range []string{"policy", "invalid", "duplicate_kind", "duplicate_binding", "alias_binding", "foreign_effect", "ambiguous_invalid", "duplicate_error"} {
		t.Run(variant, func(t *testing.T) {
			client := NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				resp, err := tr.Send(ctx, &plugin.Request{Type: plugin.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: variant})
				if err != nil {
					return nil, err
				}
				return hostproto.DecodeDaemonResponse(method, resp)
			}, nil)
			params, _ := guardedClientRequest(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err := client.SubmitGuarded(ctx, params)
			var disposition interface{ SubmissionDisposition() string }
			want := "unknown"
			if variant == "policy" || variant == "invalid" {
				want = "rejected"
			}
			if !errors.As(err, &disposition) || disposition.SubmissionDisposition() != want {
				t.Fatalf("original %s classified %v; want %s", variant, err, want)
			}
			if strings.Contains(fmt.Sprintf("%+v %#v", err, err), "private-owner-canary") {
				t.Fatal("original refusal leaked bearer")
			}
		})
	}
}
