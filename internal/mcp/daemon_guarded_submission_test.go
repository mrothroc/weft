package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

type guardedProtocolPort interface {
	LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error)
	SubmitGuarded(context.Context, hostproto.EnqueueParams) (hostproto.EnqueueResult, error)
}

func guardedClientRequest(t *testing.T) (hostproto.EnqueueParams, hostproto.EnqueueResult) {
	t.Helper()
	run := executor.RunAdmission{RunID: "run", Placement: "pool", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	body, err := json.Marshal(EnqueueRequest{AdmissionKey: "provider-key", Run: run, TaskID: "task", RequiredEngine: "engine", Labels: map[string]string{"project_root": "/project"}, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(body)
	if err != nil {
		t.Fatal(err)
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "key", ProviderAdmissionKey: "provider-key", RunID: run.RunID, InputDigest: strings.Repeat("a", 64), TaskID: "task", SessionID: "session", PreparationID: "preparation", RepoRoot: "/project"}
	handle := daemonproto.DispatchLifecycleHandle{Generation: "2", ClaimID: "claim", Token: "private-handle-canary"}
	params := hostproto.EnqueueParams{RunContractVersion: 1, Request: body, AvailableExecutors: []string{}, ExpectedDedupNamespaceID: "namespace", LifecycleBinding: &binding, LifecycleHandle: &handle, AcceptanceEffectID: "acceptance", RequestDigest: digest, SessionOwnershipToken: "private-owner-canary"}
	commandDigest, err := daemonproto.DispatchAcceptanceDigest(binding, digest)
	if err != nil {
		t.Fatal(err)
	}
	receipt := daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: binding, EffectID: "acceptance", Kind: "acceptance", CommandDigest: commandDigest, AppliedGeneration: "1", Result: "applied", AcknowledgedAt: run.DispatchedAt, RequestDigest: digest, RunAdmission: &run}
	return params, hostproto.EnqueueResult{RunContractVersion: 1, AdmissionKey: "provider-key", RunAdmission: run, Status: "accepted", DedupNamespaceID: "namespace", LifecycleReceipt: &receipt}
}

func TestProtocolGuardedSubmissionBoundary(t *testing.T) {
	for _, mode := range []string{"accepted", "missing_receipt", "foreign_effect", "duplicate", "synthetic_refusal", "transport_error", "invalid_request"} {
		t.Run(mode, func(t *testing.T) {
			params, result := guardedClientRequest(t)
			calls := 0
			sourceCalls := 0
			progress := ""
			cause := errors.New("private-owner-canary private-handle-canary")
			client := NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				calls++
				if method != hostproto.MethodEnqueue {
					t.Fatalf("wrong method %s", method)
				}
				decoded, err := hostproto.DecodeGuardedEnqueueParams(raw)
				if err != nil {
					t.Fatal(err)
				}
				if string(decoded.Request) != string(params.Request) || decoded.RequestDigest != params.RequestDigest || decoded.AcceptanceEffectID != params.AcceptanceEffectID || decoded.LifecycleHandle.Token != params.LifecycleHandle.Token || decoded.SessionOwnershipToken != params.SessionOwnershipToken {
					t.Fatal("frozen authority changed")
				}
				if len(decoded.AvailableExecutors) != 0 {
					t.Fatal("replay inventory changed")
				}
				plugin.ProgressFromContext(ctx)(decoded.SessionOwnershipToken + decoded.LifecycleHandle.Token)
				switch mode {
				case "missing_receipt":
					result.LifecycleReceipt = nil
				case "foreign_effect":
					result.LifecycleReceipt.EffectID = "foreign"
				case "synthetic_refusal":
					return nil, &transport.ProtocolError{Code: transport.ProtocolCodeInvalid, Message: cause.Error()}
				case "transport_error":
					return nil, cause
				}
				encoded, err := json.Marshal(result)
				if mode == "duplicate" {
					encoded = []byte(strings.Replace(string(encoded), `"status":"accepted"`, `"status":"rejected","status":"accepted"`, 1))
				}
				return encoded, err
			}, func() []string { sourceCalls++; return []string{} })
			port, ok := any(client).(guardedProtocolPort)
			if !ok {
				t.Fatal("missing guarded protocol port")
			}
			if mode == "invalid_request" {
				params.SessionOwnershipToken = ""
			}
			got, err := port.SubmitGuarded(plugin.WithProgress(t.Context(), func(s string) { progress += s }), params)
			if mode == "accepted" {
				if err != nil || got.LifecycleReceipt == nil || got.LifecycleReceipt.AppliedGeneration != "1" {
					t.Fatalf("historical receipt replay failed: %v", err)
				}
			} else {
				var classified interface{ SubmissionDisposition() string }
				want := "unknown"
				if mode == "invalid_request" {
					want = "rejected"
				}
				if !errors.As(err, &classified) || classified.SubmissionDisposition() != want {
					t.Fatalf("disposition: %v want %s", err, want)
				}
				if strings.Contains(fmt.Sprintf("%+v %#v", err, err), "private-") {
					t.Fatal("bearer in diagnostic")
				}
				if mode == "transport_error" && !errors.Is(err, cause) {
					t.Fatal("lost internal cause")
				}
			}
			if mode == "invalid_request" {
				if calls != 0 || sourceCalls != 0 {
					t.Fatal("invalid authority reached provider or inventory")
				}
			} else if calls != 1 || sourceCalls != 1 || progress == "" || strings.Contains(progress, "private-") {
				t.Fatalf("calls=%d inventory=%d progress=%q", calls, sourceCalls, progress)
			}
		})
	}
}
