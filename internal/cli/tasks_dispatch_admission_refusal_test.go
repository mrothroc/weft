package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

func TestGuardedAdmissionRefusalRendersBoundReason(t *testing.T) {
	for _, surface := range []string{"cli", "mcp"} {
		for _, refusal := range []string{"policy", "capability_absent"} {
			t.Run(surface+"/"+refusal, func(t *testing.T) {
				invoke := admissionPolicyFixture(t, refusal)
				calls := 0
				tool, _ := admissionPolicyTool(t, false, false, nil, func(ctx context.Context, next mcp.DaemonInvoke, method string, raw json.RawMessage) (json.RawMessage, error) {
					switch {
					case method == daemonproto.MethodDispatchLifecycleContract && refusal == "capability_absent":
						return invoke(ctx, method, raw)
					case method == hostproto.MethodEnqueue:
						calls++
						return invoke(ctx, method, raw)
					default:
						return next(ctx, method, raw)
					}
				})
				var output string
				if surface == "cli" {
					out := singleShotCommandFixture(t)
					setDispatchParityCLI(t, tool)
					tasksDispatchCmd.SetArgs([]string{"fixture-task", "--executor", "fixture"})
					if err := tasksDispatchCmd.Execute(); err != nil {
						output = err.Error()
					} else {
						t.Fatalf("CLI accepted refusal: %s", out)
					}
				} else {
					output = admissionPolicyMCP(t, tool, "", true)
				}
				t.Log(output)
				if strings.Contains(output, "private-provider-canary") {
					t.Fatal("provider diagnostic leaked")
				}
				if refusal == "capability_absent" {
					const want = "provider daemon provider requires provider_lifecycle_receipts_required (dispatch_lifecycle_contract); upgrade/restart before retrying. No new occurrence was submitted. Recovery for retained occurrences uses weft dispatch-recovery"
					if calls != 0 || output != want {
						t.Fatalf("capability refusal changed: calls=%d, %s", calls, output)
					}
					return
				}
				if calls != 1 || !strings.Contains(output, "task_hold_conflict") ||
					!strings.Contains(output, "task is already claimed") || !strings.Contains(output, "do not pre-claim") ||
					strings.Contains(output, "provider lifecycle capability unavailable") {
					t.Fatalf("missing policy guidance: calls=%d, %s", calls, output)
				}
				if surface == "mcp" {
					var result struct {
						Reason  string `json:"reason_code"`
						Outcome string `json:"submission_outcome"`
					}
					if err := json.Unmarshal([]byte(output), &result); err != nil || result.Reason != "task_hold_conflict" || result.Outcome != "rejected" {
						t.Fatalf("MCP did not publish the bound rejection: %s, %v", output, err)
					}
				}
			})
		}
	}
}

func TestFreshPoolPreflightPrecedesPreparation(t *testing.T) {
	for _, variant := range []string{"refused", "foreign_reply", "admitted", "unadvertised", "unsupported_push"} {
		t.Run(variant, func(t *testing.T) {
			unsupportedPush := variant == "unsupported_push"
			invoke := admissionPolicyFixture(t, variant)
			var calls []string
			upload := &admissionPolicyUploader{}
			tool, root := admissionPolicyTool(t, variant != "unadvertised", false, upload, func(ctx context.Context, next mcp.DaemonInvoke, method string, raw json.RawMessage) (json.RawMessage, error) {
				switch method {
				case daemonproto.MethodDispatchLifecycleContract:
					result, err := next(ctx, method, raw)
					if err != nil || unsupportedPush {
						return result, err
					}
					// Simulate a push-capable provider for the policy cases and keep its SQLite receipt authority.
					contract, err := daemonproto.DecodeDispatchLifecycleContractResult(result)
					if err != nil {
						return nil, err
					}
					contract.GuardedDispatchModes = []string{daemonproto.DispatchModePoll, daemonproto.DispatchModePush}
					return json.Marshal(contract)
				case daemonproto.MethodPoolAdmissionCheck:
					calls = append(calls, method)
					return invoke(ctx, method, raw)
				case daemonproto.MethodWorkSessionReserve, daemonproto.MethodDispatchLifecycleOpen,
					daemonproto.MethodDispatchLifecycleApply, daemonproto.MethodWorkSessionRelease, hostproto.MethodEnqueue:
					calls = append(calls, method)
					if method == hostproto.MethodEnqueue && variant == "refused" {
						return invoke(ctx, method, raw)
					}
				}
				return next(ctx, method, raw)
			})
			refused := variant == "refused" || variant == "foreign_reply" || unsupportedPush
			output := admissionPolicyMCP(t, tool, "cloud", refused)
			if unsupportedPush {
				var diagnostic dispatch.AdhocDiagnostic
				if err := json.Unmarshal([]byte(output), &diagnostic); err != nil || diagnostic.Code != daemonproto.CodeInvalidParams || diagnostic.ErrorKind != daemonproto.ErrorKindDispatchModeUnsupported || diagnostic.Details["submission_outcome"] != string(dispatch.SubmissionNotSubmitted) {
					t.Errorf("expected mode refusal before admission policy: %s, %v", output, err)
				}
			}
			if variant == "refused" && !strings.Contains(output, "task_hold_conflict") {
				t.Errorf("missing early policy guidance: %s", output)
			}
			if variant == "foreign_reply" && strings.Contains(output, "task_hold_conflict") {
				t.Errorf("foreign reply supplied the policy reason: %s", output)
			}

			journal := filepath.Join(root, ".weft", "daemon.db")
			var preparations, admissions, handles, evidence int
			if _, err := os.Stat(journal); err == nil {
				preparations, admissions, handles, evidence = admissionPolicyJournalCounts(t, journal)
			} else if !os.IsNotExist(err) || !refused {
				t.Fatal(err)
			}
			if refused {
				wantCalls := []string{daemonproto.MethodPoolAdmissionCheck}
				if unsupportedPush {
					// The advertised preflight would refuse this request if called.
					wantCalls = nil
				}
				if !slices.Equal(calls, wantCalls) || upload.calls != 0 ||
					preparations != 0 || admissions != 0 || handles != 0 || evidence != 0 {
					t.Fatalf("early refusal trace changed: calls=%v want=%v uploads=%d journal preparations=%d admissions=%d handles=%d evidence=%d",
						calls, wantCalls, upload.calls, preparations, admissions, handles, evidence)
				}
				t.Log("early refusal left zero preparations, admissions, handles, provider receipts and uploads")
			} else if upload.calls != 1 || preparations != 1 || admissions != 1 || handles != 1 || evidence == 0 ||
				len(calls) == 0 || (calls[0] == daemonproto.MethodPoolAdmissionCheck) != (variant == "admitted") {
				t.Fatalf("admission changed: calls=%v uploads=%d journal preparations=%d admissions=%d handles=%d evidence=%d",
					calls, upload.calls, preparations, admissions, handles, evidence)
			}
		})
	}
}

func admissionPolicyJournalCounts(t *testing.T, path string) (preparations, admissions, handles, evidence int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for table, count := range map[string]*int{
		"dispatch_preparations": &preparations, "dispatch_admissions": &admissions,
		"dispatch_provider_handles": &handles, "dispatch_provider_evidence": &evidence,
	} {
		var exists bool
		if err := db.QueryRowContext(t.Context(), "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)", table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(count); err != nil { // #nosec G202 -- Table names come from the fixed list above.
				t.Fatal(err)
			}
		}
	}
	return
}

type admissionPolicyUploader struct{ calls int }

func (u *admissionPolicyUploader) Upload(context.Context, string, string) (*daemonproto.WorkspaceUploadResult, error) {
	u.calls++
	return &daemonproto.WorkspaceUploadResult{ArtifactURI: "fixture://workspace", SHA256: strings.Repeat("a", 64)}, nil
}

func admissionPolicyTool(t *testing.T, preflight, declared bool, upload mcp.WorkspaceUploader, route func(context.Context, mcp.DaemonInvoke, string, json.RawMessage) (json.RawMessage, error)) (*mcp.DaemonTool, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(parityPoolWorkflow), 0600); err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	queue := newDispatchProviderQueue(t, root, "fixture-task")
	protocol := mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return route(ctx, queue.invoke, method, raw)
	}, func() []string { return []string{"fixture"} }).WithPoolAdmissionCheck(preflight)
	protocol.WithPoolOptionsResolver(declared)
	return mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{
		ProjectRoot: root, Enqueuer: protocol, WorkspaceUploader: upload,
		DispatchDeps:    &mcp.DispatchDeps{Hydrator: dispatchTestHydrator{}},
		ProcessResolver: resolver, WorkflowStartStateResolver: parityStartState{},
	}), root
}

func admissionPolicyMCP(t *testing.T, tool *mcp.DaemonTool, target string, refused bool) string {
	t.Helper()
	var req gomcp.CallToolRequest
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{"action": "enqueue", "task_id": "fixture-task", "target": target, "executor": "fixture"}
	result, err := tool.Handle(t.Context(), req)
	if err != nil || result == nil || result.IsError != refused || len(result.Content) == 0 {
		t.Fatalf("MCP refusal expected=%v: %+v, %v", refused, result, err)
	}
	return result.Content[0].(gomcp.TextContent).Text
}

func admissionPolicyFixture(t *testing.T, variant string) mcp.DaemonInvoke {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransportNamed(self, "admission-fixture", "-test.run=^TestAdmissionPolicyFixtureChild$", "--", "admission-policy-fixture", variant)
	home := t.TempDir()
	tr.SetEnv("HOME", home)
	tr.SetEnv("WEFT_HOME", home)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err = plugin.Handshake(tr, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	return func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		response, err := tr.Send(ctx, &transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: params, RequestID: method})
		if err != nil {
			return nil, err
		}
		return hostproto.DecodeDaemonResponse(method, response)
	}
}

func TestAdmissionPolicyFixtureChild(t *testing.T) {
	n := len(os.Args)
	if n < 2 || os.Args[n-2] != "admission-policy-fixture" {
		return
	}
	variant := os.Args[n-1]
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(2)
	}
	if err := writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "admission-fixture", Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion}); err != nil {
		os.Exit(2)
	}
	for {
		raw, err := reader.ReadFrame()
		if err != nil {
			os.Exit(0)
		}
		var req transport.Request
		if json.Unmarshal(raw, &req) != nil {
			os.Exit(2)
		}
		if req.Type == transport.TypeShutdown {
			os.Exit(0)
		}
		response := transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID}
		switch req.Method {
		case daemonproto.MethodDispatchLifecycleContract:
			response.Error = &transport.ProtocolError{Code: "METHOD_NOT_SUPPORTED", Message: "private-provider-canary"}
		case daemonproto.MethodPoolAdmissionCheck:
			p, decodeErr := daemonproto.DecodePoolAdmissionCheckParams(req.Params)
			if decodeErr != nil {
				os.Exit(2)
			}
			result := daemonproto.PoolAdmissionCheckResult{PoolAdmissionCheckParams: p, MayBegin: variant == "admitted"}
			if !result.MayBegin {
				result.Reason = "task_hold_conflict"
			}
			if variant == "foreign_reply" {
				result.TaskID = "foreign-task"
			}
			response.Result, err = json.Marshal(result)
		case daemonproto.MethodResolvePoolOptions:
			if variant == "crash" {
				os.Exit(2)
			}
			response.Error, err = daemonproto.EncodeResolvePoolOptionsRefusal(variant)
		case hostproto.MethodEnqueue:
			if variant == "late" {
				response.Error = daemonproto.ErrorWithKindAndReason("INVALID_PARAMS", "private-provider-canary", "dispatch_options_invalid", "patch_policy_missing")
				break
			}
			p, decodeErr := hostproto.DecodeGuardedEnqueueParams(req.Params)
			if decodeErr != nil {
				os.Exit(2)
			}
			response.Error, err = daemonproto.EncodeDispatchAdmissionPolicyRefusal(daemonproto.DispatchAdmissionPolicyRefusal{
				ErrorKind: daemonproto.ErrorKindAdmissionPolicyRefused, Reason: "task_hold_conflict",
				Binding: *p.LifecycleBinding, Generation: p.LifecycleHandle.Generation, ClaimID: p.LifecycleHandle.ClaimID,
				AcceptanceEffectID: p.AcceptanceEffectID, RequestDigest: p.RequestDigest,
			})
			if err == nil {
				response.Error.Message = "private-provider-canary"
			}
		default:
			os.Exit(2)
		}
		if err != nil || writer.WriteFrame(response) != nil {
			os.Exit(2)
		}
	}
}

func TestGuardedDispatchOptionsInvalidAfterReserve(t *testing.T) {
	testPoolOptionDiagnostic(t, "late", false)
	t.Run("declared", func(t *testing.T) { testPoolOptionDiagnostic(t, "late", true) })
}

func TestPoolOptionsRefusalSurfaces(t *testing.T) {
	for _, reason := range []string{"missing", "invalid", "incompatible", "config_unavailable", "shape", "size"} {
		t.Run(reason, func(t *testing.T) { testPoolOptionDiagnostic(t, reason, true) })
	}
}

func testPoolOptionDiagnostic(t *testing.T, variant string, declared bool) {
	for _, surface := range []string{"cli", "mcp"} {
		t.Run(surface, func(t *testing.T) {
			invoke := admissionPolicyFixture(t, variant)
			var calls []string
			tool, root := admissionPolicyTool(t, false, declared, nil, func(ctx context.Context, next mcp.DaemonInvoke, method string, raw json.RawMessage) (json.RawMessage, error) {
				calls = append(calls, method)
				if method == daemonproto.MethodResolvePoolOptions && variant == "late" {
					return json.RawMessage(`{"version":1,"provider_options":{}}`), nil
				}
				if method == hostproto.MethodEnqueue || method == daemonproto.MethodResolvePoolOptions {
					return invoke(ctx, method, raw)
				}
				return next(ctx, method, raw)
			})
			var output string
			if surface == "cli" {
				singleShotCommandFixture(t)
				setDispatchParityCLI(t, tool)
				tasksDispatchCmd.SetArgs([]string{"fixture-task", "--executor", "fixture"})
				err := tasksDispatchCmd.Execute()
				if err == nil {
					t.Fatalf("accepted refusal: %v", calls)
				}
				output = err.Error()
			} else {
				output = admissionPolicyMCP(t, tool, "", true)
			}
			t.Log(output, calls)
			reason := variant
			if variant == "late" {
				reason = "patch_policy_missing"
				if (calls[0] == "resolve_pool_options") != declared || !strings.Contains(output, "rejected") || !strings.Contains(output, "run_id") || strings.Contains(output, "not_submitted") {
					t.Errorf("wrong submission state: %s", output)
				}
				for _, method := range []string{"work_session_reserve", "enqueue"} {
					if strings.Count(strings.Join(calls, " "), method) != 1 {
						t.Errorf("expected one %s: %v", method, calls)
					}
				}
				db, err := sql.Open("sqlite", "file:"+filepath.Join(root, ".weft", "daemon.db")+"?mode=ro")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				var raw []byte
				if err = db.QueryRowContext(t.Context(), "SELECT state FROM dispatch_enqueue_submissions").Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var sub admissionstore.Submission
				if err = json.Unmarshal(raw, &sub); err != nil || !sub.Compensated() || !sub.Sealed || sub.Outcome != "rejected" || sub.Effects["abandon"].State != "ack" || sub.Effects["seal_rejected"].State != "ack" {
					t.Fatalf("unsettled: %v %s", err, raw)
				}
			} else if !slices.Equal(calls, []string{"resolve_pool_options"}) || strings.Contains(output, "run_id") {
				t.Errorf("early refusal crossed boundary: %v", calls)
			}
			if strings.Contains(output, "private-provider-canary") || strings.Contains(output, "provider lifecycle capability unavailable") {
				t.Errorf("unsafe or generic refusal: %s", output)
			}
			if surface == "cli" {
				if !strings.Contains(output, `code="INVALID_PARAMS"`) || !strings.Contains(output, `reason_code="`+reason+`"`) {
					t.Errorf("missing fields: %s", output)
				}
			} else {
				var d dispatch.AdhocDiagnostic
				if err := json.Unmarshal([]byte(output), &d); err != nil || d.Code != "INVALID_PARAMS" || d.ReasonCode != reason {
					t.Errorf("missing fields: %s", output)
				}
			}
		})
	}
}

func TestPoolOptionsStdioFailure(t *testing.T) {
	for _, variant := range []string{"crash", "missing"} {
		t.Run(variant, func(t *testing.T) {
			invoke := admissionPolicyFixture(t, variant)
			var calls []string
			tool, root := admissionPolicyTool(t, false, true, nil, func(ctx context.Context, _ mcp.DaemonInvoke, method string, raw json.RawMessage) (json.RawMessage, error) {
				calls = append(calls, method)
				return invoke(ctx, method, raw)
			})
			path := filepath.Join(root, ".weft", "daemon.db")
			if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			out := admissionPolicyMCP(t, tool, "", true)
			if !slices.Equal(calls, []string{"resolve_pool_options"}) || variant == "crash" && !strings.Contains(out, "pool option resolution failed") {
				t.Fatalf("%s: %v", out, calls)
			}
			db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var rows int
			err = db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM dispatch_admissions)+(SELECT count(*) FROM dispatch_preparations)+(SELECT count(*) FROM dispatch_enqueue_submissions)+(SELECT count(*) FROM dispatch_enqueue_attempts)`).Scan(&rows)
			if err != nil || rows != 0 {
				t.Fatalf("rows=%d err=%v", rows, err)
			}
		})
	}
}
