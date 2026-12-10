package conformancetest

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	p "wefthq.dev/weft/core/plugin/daemonproto"
)

// PlacementProviderFixture exposes the real provider boundary and a read-only
// count of committed admission and workspace effects. Refusals must cross the
// same typed boundary as normal requests.
type PlacementProviderFixture struct {
	Resolve func(name string) error
	Call    func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	Effects func() PlacementProviderEffects
	// Settle drives the fixture to a settled terminal report after upload.
	Settle func(context.Context, p.PlacementTerminalReceiptParams) error
}

// PlacementProviderEffects counts committed effects, excluding neutral reads.
type PlacementProviderEffects struct{ Admissions, Uploads int }

// PlacementProviderFactory provisions a fresh fixture for a known placement.
// In a refusal case it configures the resolver or provider to return the
// specified typed error, then observes the same production path as success.
type PlacementProviderFactory func(t *testing.T, placement string, refusal error) PlacementProviderFixture

// RunPlacementProvider tests the named placement registration and provider wire.
func RunPlacementProvider(t *testing.T, factory PlacementProviderFactory) {
	const name = "test-edge"
	for _, tc := range []struct {
		name    string
		refusal error
	}{
		{"unregistered", &p.UnregisteredPlacementError{Placement: name}},
		{"disabled", &p.DisabledPlacementProviderError{Placement: name, Reason: p.PlacementProviderInactive}},
		{"budget_exceeded", &p.PlacementProviderRefusalError{Placement: name, ProviderCode: "BUDGET_EXCEEDED", ProviderDetails: map[string]any{"remaining": int32(0)}}},
		{"budget_unavailable", &p.PlacementProviderRefusalError{Placement: name, ProviderCode: "BUDGET_UNAVAILABLE", Retryable: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := factory(t, name, tc.refusal)
			err := f.Resolve(name)
			switch want := tc.refusal.(type) {
			case *p.UnregisteredPlacementError:
				var got *p.UnregisteredPlacementError
				if !errors.As(err, &got) || got.Placement != want.Placement || got.ErrorCode() != "PLACEMENT_UNREGISTERED" {
					t.Fatalf("unregistered placement: %v", err)
				}
			case *p.DisabledPlacementProviderError:
				var got *p.DisabledPlacementProviderError
				if !errors.As(err, &got) || got.Placement != want.Placement || got.Reason != want.Reason || got.ErrorCode() != "PLACEMENT_PROVIDER_DISABLED" {
					t.Fatalf("disabled provider: %v", err)
				}
			case *p.PlacementProviderRefusalError:
				if err != nil {
					t.Fatal(err)
				}
				_, request := placementRequest(t, name, placementContract(t, f, name))
				_, err = f.Call(t.Context(), p.MethodEnqueue, placementJSON(t, request))
				var got *p.PlacementProviderRefusalError
				if !errors.As(err, &got) || got.Placement != want.Placement || got.ProviderCode != want.ProviderCode || got.Retryable != want.Retryable || got.ErrorCode() != "PLACEMENT_PROVIDER_REFUSED" {
					t.Fatalf("provider refusal: %v", err)
				}
				if string(placementJSON(t, got.ProviderDetails)) != string(placementJSON(t, want.ProviderDetails)) {
					t.Fatal("provider details changed")
				}
			}
			if f.Effects() != (PlacementProviderEffects{}) {
				t.Fatal("refusal committed effects")
			}
		})
	}
	t.Run("admission_and_receipts", func(t *testing.T) {
		f := factory(t, name, nil)
		if err := f.Resolve(name); err != nil {
			t.Fatal(err)
		}
		descriptor := placementContract(t, f, name)
		req, params := placementRequest(t, name, descriptor)
		wire := placementJSON(t, params)
		_, decoded, err := p.DecodePlacementEnqueueParams(wire, descriptor)
		if err != nil || string(placementJSON(t, decoded)) != string(placementJSON(t, req)) {
			t.Fatalf("enqueue round trip: %v", err)
		}
		upload := p.WorkspaceUploadRequest{PlacementTerminalReceiptParams: p.PlacementTerminalReceiptParams{
			RunAdmission: req.Run, AdmissionKey: req.AdmissionKey, DedupNamespaceID: params.ExpectedDedupNamespaceID,
		}, TaskID: req.TaskID, SourceRoot: req.Labels["project_root"], SourceRef: "source-frozen", RequestDigest: params.RequestDigest}
		if _, err := f.Call(t.Context(), p.MethodPlacementUploadWorkspace, placementJSON(t, upload)); err == nil {
			t.Fatal("upload before acceptance")
		}
		for _, invalid := range []string{
			strings.Replace(string(wire), `"task_id":"test-task"`, `"task_id":"test-task","task_id":"test-task"`, 1),
			strings.Replace(string(wire), `"task_id":"test-task"`, `"TASK_ID":"test-task"`, 1),
			strings.Replace(string(wire), `"task_id":"test-task"`, `"task_id":"test-task","unknown":true`, 1),
			string(wire) + "{}",
		} {
			if _, err := f.Call(t.Context(), p.MethodEnqueue, []byte(invalid)); err == nil {
				t.Fatal("accepted malformed enqueue")
			}
		}
		// Recompute the digest for closed-shape violations so a digest mismatch
		// cannot conceal a permissive request decoder.
		for _, member := range []string{`"unknown":true`, `"image_selection":null`, `"required_engine":""`} {
			invalid := params
			invalid.Request = append([]byte("{"+member+","), params.Request[1:]...)
			if strings.Contains(member, `"image_selection"`) {
				invalid.Request = []byte(strings.Replace(string(params.Request), `"image_selection":"configured-image"`, member, 1))
			}
			var err error
			invalid.RequestDigest, err = p.DispatchRequestDigest(invalid.Request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.Call(t.Context(), p.MethodEnqueue, placementJSON(t, invalid)); err == nil {
				t.Fatal("accepted invalid closed request member")
			}
		}
		if f.Effects() != (PlacementProviderEffects{}) {
			t.Fatal("malformed request or unaccepted upload committed effects")
		}
		accepted := placementCall(t, f, p.MethodEnqueue, wire)
		acceptedReceipt, err := p.DecodePlacementEnqueueResult(accepted, params, descriptor)
		if err != nil {
			t.Fatal(err)
		}
		replay := placementCall(t, f, p.MethodEnqueue, wire)
		replayedReceipt, err := p.DecodePlacementEnqueueResult(replay, params, descriptor)
		if err != nil || string(placementJSON(t, acceptedReceipt)) != string(placementJSON(t, replayedReceipt)) || f.Effects() != (PlacementProviderEffects{Admissions: 1}) {
			t.Fatalf("exact replay changed receipt or effects: %v", err)
		}
		wrong := upload
		wrong.RunAdmission.RunID = "other-run"
		if _, err := f.Call(t.Context(), p.MethodPlacementUploadWorkspace, placementJSON(t, wrong)); err == nil || f.Effects() != (PlacementProviderEffects{Admissions: 1}) {
			t.Fatal("wrong-run upload was not refused before effects")
		}
		pending := placementCall(t, f, p.MethodPlacementTerminalReceipt, placementJSON(t, upload.PlacementTerminalReceiptParams))
		pendingResult, err := p.DecodePlacementTerminalReceiptResult(pending, upload.PlacementTerminalReceiptParams)
		if err != nil || pendingResult.Receipt != nil {
			t.Fatalf("pending terminal: %v", err)
		}
		staged := placementCall(t, f, p.MethodPlacementUploadWorkspace, placementJSON(t, upload))
		stagedReceipt, err := p.DecodeWorkspaceUploadReceipt(staged, upload)
		if err != nil {
			t.Fatal(err)
		}
		uploadReplay := placementCall(t, f, p.MethodPlacementUploadWorkspace, placementJSON(t, upload))
		replayedUpload, err := p.DecodeWorkspaceUploadReceipt(uploadReplay, upload)
		if err != nil || string(placementJSON(t, stagedReceipt)) != string(placementJSON(t, replayedUpload)) || f.Effects() != (PlacementProviderEffects{Admissions: 1, Uploads: 1}) {
			t.Fatal("upload replay changed receipt or effects")
		}
		if err := f.Settle(t.Context(), upload.PlacementTerminalReceiptParams); err != nil {
			t.Fatal(err)
		}
		settled := placementCall(t, f, p.MethodPlacementTerminalReceipt, placementJSON(t, upload.PlacementTerminalReceiptParams))
		terminal, err := p.DecodePlacementTerminalReceiptResult(settled, upload.PlacementTerminalReceiptParams)
		if err != nil || terminal.Receipt == nil {
			t.Fatalf("settled terminal: %v", err)
		}
		if _, err := p.DecodePlacementTerminalReceiptResult(settled, wrong.PlacementTerminalReceiptParams); err == nil {
			t.Fatal("terminal accepted wrong run")
		}
		wrong = upload
		wrong.DedupNamespaceID = "other-namespace"
		if _, err := p.DecodePlacementTerminalReceiptResult(settled, wrong.PlacementTerminalReceiptParams); err == nil {
			t.Fatal("terminal accepted wrong namespace")
		}
	})
}

func placementContract(t *testing.T, f PlacementProviderFixture, name string) p.PlacementProviderContractResult {
	t.Helper()
	req := p.PlacementProviderContractParams{Placement: name}
	raw := placementCall(t, f, p.MethodPlacementProviderContract, placementJSON(t, req))
	contract, err := p.DecodePlacementProviderContractResult(raw, req)
	if err != nil {
		t.Fatal(err)
	}
	return contract
}

func placementRequest(t *testing.T, name string, descriptor p.PlacementProviderContractResult) (p.PlacementEnqueueRequest, p.EnqueueParams) {
	t.Helper()
	req := p.PlacementEnqueueRequest{
		EnqueueAdmissionFacts: p.EnqueueAdmissionFacts{AdmissionKey: "key", Run: executor.RunAdmission{RunID: "run", Placement: name, DispatchedAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)},
			TaskID: "test-task", TaskSpec: []byte(`{"work":"fixture"}`), Labels: map[string]string{"project_root": filepath.Join(t.TempDir(), "source")}},
		Contract:       p.EnqueueContract{ExecutionTimeout: "1m", ExecutionSettingsVersion: 1, ExecutorDefaults: descriptor.ExecutorDefaults},
		ImageSelection: "configured-image",
	}
	body := placementJSON(t, req)
	digest, err := p.DispatchRequestDigest(body)
	if err != nil {
		t.Fatal(err)
	}
	return req, p.EnqueueParams{RunContractVersion: 1, Request: body, AvailableExecutors: []string{}, ExpectedDedupNamespaceID: descriptor.DedupNamespaceID, RequestDigest: digest}
}

func placementJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func placementCall(t *testing.T, f PlacementProviderFixture, method string, raw json.RawMessage) json.RawMessage {
	t.Helper()
	out, err := f.Call(t.Context(), method, raw)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}
