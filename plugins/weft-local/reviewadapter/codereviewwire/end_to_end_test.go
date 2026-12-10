package codereview_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	codereview "wefthq.dev/weft/plugins/weft-local/reviewadapter/codereviewwire"
)

// The provider fingerprints the payload captured at the actual host transport.
func TestEndToEnd_ClientSHAMatchesEnvelopeProjectData(t *testing.T) {
	cases := []struct {
		name  string
		build func() ([]byte, error)
	}{
		{
			name: "inline_single_file",
			build: func() ([]byte, error) {
				return codereview.MarshalInline(
					map[string]string{"foo.go": "package foo\n"},
					"foo.go", "", "", "",
				)
			},
		},
		{
			name: "inline_multi_file_with_metadata",
			build: func() ([]byte, error) {
				return codereview.MarshalInline(
					map[string]string{
						"a.go": "package a\n",
						"b.go": "package b\n",
					},
					"a.go", "two-file change", "proj", "rel",
				)
			},
		},
		{
			name: "worker_slim",
			build: func() ([]byte, error) {
				return codereview.MarshalSlim(
					[]string{"a.go", "b.go"}, "diff", "HEAD", "",
				)
			},
		},
		{
			name: "edge_cases_whitespace_and_dedup",
			build: func() ([]byte, error) {
				return codereview.MarshalSlim(
					[]string{"./b.go", "a.go", "b.go", "  c.go ", "."},
					"", "", "",
				)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			producerBytes, err := tc.build()
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			fields := captureGateParams(t, t.Context(), &process.GateRouteRequest{
				GateName: "code_review", ReviewType: "code", Artifact: codereview.Artifact{Bytes: producerBytes},
			})
			payload := fields["project_data"]
			if !bytes.Equal(payload, producerBytes) {
				t.Fatalf("routed payload changed:\n got: %s\nwant: %s", payload, producerBytes)
			}
			if got, want := sha256Hex(string(payload)), sha256Hex(string(producerBytes)); got != want {
				t.Fatalf("routed payload SHA = %s, want %s", got, want)
			}
		})
	}
}

func TestRoutedGateEnvelopeShape(t *testing.T) {
	code, err := codereview.NewArtifactFromFiles(map[string]string{"example.go": "package example\n"}, "example.go", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	root := "/workspace/repo"
	neutral := worker.WorkflowGateInput{Root: root, TaskID: "t-12", Title: "Refresh the build summary"}
	neutralBytes, err := json.Marshal(neutral)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"disputes", "focus", "gate_name", "project_data", "review_kind", "root", "type"}
	var firstKeys []string
	for _, tc := range []struct {
		label, name, selector string
		artifact              any
		payload               json.RawMessage
	}{
		{"code", "code_review", "code", code, code.Bytes},
		{"neutral", "design_review", "design_review", neutral, neutralBytes},
	} {
		t.Run(tc.label, func(t *testing.T) {
			dispatch := &executor.GateDisputeDispatch{
				GateName: tc.name,
				Disputes: []executor.GateDispute{{
					FindingRef: "eval-17/1", Claim: "The return value is checked by the caller.",
					Evidence: []executor.GateDisputeEvidence{{Path: "example.go", Line: 12}},
				}},
			}
			ctx := executor.WithGateDisputeDispatch(plugin.WithReviewFocus(t.Context(), "correctness"), dispatch)
			fields := captureGateParams(t, ctx, &process.GateRouteRequest{
				GateName: tc.name, ReviewType: tc.selector, Root: root, Artifact: tc.artifact,
			})
			keys := slices.Sorted(maps.Keys(fields))
			if !slices.Equal(keys, wantKeys) {
				t.Errorf("sent params keys = %v, want %v", keys, wantKeys)
			}
			if firstKeys == nil {
				firstKeys = keys
			} else if !slices.Equal(keys, firstKeys) {
				t.Errorf("neutral params keys = %v, code params keys = %v", keys, firstKeys)
			}
			wantValues := map[string]any{"gate_name": tc.name, "type": tc.selector, "review_kind": "change", "root": root, "focus": "correctness", "disputes": dispatch.Disputes}
			for key, value := range wantValues {
				want, err := json.Marshal(value)
				if err != nil || !bytes.Equal(fields[key], want) {
					t.Errorf("%s = %s, want %s, marshal error: %v", key, fields[key], want, err)
				}
			}
			if !bytes.Equal(fields["project_data"], tc.payload) {
				t.Errorf("artifact = %s, want %s", fields["project_data"], tc.payload)
			}
			if !dispatch.Responded || dispatch.ProviderID != "fixture" {
				t.Errorf("missing dispute delivery audit: %+v", dispatch)
			}
		})
	}
}

func captureGateParams(t *testing.T, ctx context.Context, req *process.GateRouteRequest) map[string]json.RawMessage {
	t.Helper()
	transport := plugin.NewEmbeddedTransport()
	var captured map[string]json.RawMessage
	if err := transport.RegisterHandler("review", "evaluate", func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if err := json.Unmarshal(raw, &captured); err != nil {
			return nil, err
		}
		return json.Marshal(result.Result{Passed: true, GateName: req.GateName})
	}); err != nil {
		t.Fatal(err)
	}
	manager := plugin.NewPluginManager()
	manager.LoadEmbeddedWithTransport(&plugin.Manifest{
		Name: "fixture",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"review": {Enabled: true, HandlesGateTypes: []string{req.GateName}, Config: map[string]any{
				"review_kind_by_type": map[string][]string{req.GateName: {"change"}, req.ReviewType: {"change"}},
			}},
		}),
	}, transport)
	t.Cleanup(func() { _ = manager.Close() })
	router := plugin.NewProcessGateRouter(plugin.NewComponentRouter(manager))
	if _, err := router.EvaluateGate(ctx, req); err != nil {
		t.Fatal(err)
	}
	if captured == nil {
		t.Fatal("transport received no request")
	}
	return captured
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
