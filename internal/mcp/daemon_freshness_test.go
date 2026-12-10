package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

// Inspect content blocks, never search payload substrings. Exactly one host envelope.
func assertFreshness(t *testing.T, result *gomcp.CallToolResult, want string) map[string]any {
	t.Helper()
	if result == nil {
		t.Fatal("missing result and daemon_freshness")
	}
	var found map[string]any
	count := 0
	for _, block := range result.Content {
		text, ok := block.(gomcp.TextContent)
		if !ok {
			continue
		}
		var payload map[string]any
		if json.Unmarshal([]byte(text.Text), &payload) != nil {
			continue
		}
		if raw, ok := payload["daemon_freshness"]; ok {
			count++
			found, ok = raw.(map[string]any)
			if !ok {
				t.Fatal("daemon_freshness is not an object")
			}
		}
	}
	if count != 1 {
		t.Fatalf("daemon_freshness blocks = %d, want 1", count)
	}
	if found["freshness"] != want {
		t.Fatalf("freshness = %v, want %s", found["freshness"], want)
	}
	keys := map[string]any{"freshness": "", "reason": "", "evaluation_mode": "", "binary_path": "", "binary_modtime": "", "daemon_started": "", "checked_at": "", "assessment_scope": "", "cache_ttl_seconds": float64(0), "pid": float64(0), "currency_scope": "", "currency_notice": ""}
	if len(found) != len(keys) {
		t.Fatalf("envelope keys = %v", found)
	}
	for k, v := range keys {
		if reflect.TypeOf(found[k]) != reflect.TypeOf(v) {
			t.Fatalf("field %s type = %T, want %T", k, found[k], v)
		}
	}
	if found["assessment_scope"] != "admission_snapshot" || found["cache_ttl_seconds"] != float64(30) || found["pid"] != float64(os.Getpid()) {
		t.Fatalf("envelope scope/TTL/PID = %v", found)
	}
	return found
}

func TestDaemonFreshness_CachedSuccessIsAnnotated(t *testing.T) {
	enableStalenessGuard(t)
	d := fixtureDeps(writeFakeBinary(t, "weft"))
	now := time.Now()
	d.now = func() time.Time { return now }
	stats, probes := 0, 0
	stat, git := d.stat, d.git
	d.stat = func(path string) (os.FileInfo, error) { stats++; return stat(path) }
	d.git = func(ctx context.Context, root string) (string, error) { probes++; return git(ctx, root) }
	w := newStaleBinaryWatcherWithDeps(d)
	for _, name := range []string{"first", "different_tool"} {
		tool := staticTextTool{name: name, text: "body"}
		result, err := wrapToolHandlerWithStaleBinaryHardFail(tool, tool.Handle, w)(context.Background(), gomcp.CallToolRequest{})
		if err != nil {
			t.Fatal(err)
		}
		f := assertFreshness(t, result, "current")
		if f["checked_at"] != freshnessTimestamp(now) || f["evaluation_mode"] != "source" {
			t.Fatalf("cached evidence = %v", f)
		}
	}
	if stats != 1 || probes != 1 {
		t.Fatalf("extra probes: stats=%d git=%d", stats, probes)
	}
}

func TestDaemonFreshness_CurrentDisabledUnverifiable(t *testing.T) {
	seen := map[string]bool{}
	for _, state := range []string{"current", "disabled", "unverifiable"} {
		t.Run(state, func(t *testing.T) {
			enableStalenessGuard(t)
			d := fixtureDeps(writeFakeBinary(t, "weft"))
			if state == "disabled" {
				t.Setenv(EnvDisableStalenessCheck, "1")
			}
			if state == "unverifiable" {
				d.buildInfo = func() (*debug.BuildInfo, bool) { return nil, false }
			}
			w := newStaleBinaryWatcherWithDeps(d)
			calls := 0
			tool := staticTextTool{name: "plain"}
			result, err := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
				calls++
				return gomcp.NewToolResultText("ok"), nil
			}, w)(context.Background(), gomcp.CallToolRequest{})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("observed=%s isError=%t handler_called=%t", w.status().freshness, result.IsError, calls != 0)
			if result.IsError != (state == "unverifiable") || (calls == 0) != (state == "unverifiable") {
				t.Fatalf("refusal contract: state=%s isError=%t calls=%d", state, result.IsError, calls)
			}
			f := assertFreshness(t, result, state)
			if state == "disabled" && (f["reason"] != "staleness_check_disabled" || f["evaluation_mode"] != "disabled" || f["binary_path"] != "" || f["checked_at"] != "") {
				t.Fatalf("disabled invented evidence: %v", f)
			}
			seen[f["freshness"].(string)] = true
		})
	}
	if len(seen) != 3 {
		t.Errorf("current, disabled, unverifiable must be pairwise distinct: %v", seen)
	}
}

func TestDaemonFreshness_RefusalPreservesEvidence(t *testing.T) {
	for _, state := range []string{"stale", "unverifiable"} {
		t.Run(state, func(t *testing.T) {
			stamp := time.Date(2026, 9, 20, 16, 0, 0, 0, time.UTC)
			s := stalenessStatus{freshness: state, reason: "binary_rebuilt_after_start", mode: "source", path: "/fixture/weft", sourceRoot: "/fixture/source", buildRevision: "aaa", sourceRevision: "bbb", buildModified: true, diskMod: stamp.Add(3 * time.Second), startTime: stamp, checkedAt: stamp.Add(time.Minute)}
			if state == "unverifiable" {
				s.reason = "dirty_build"
			}
			result := stalenessHardFailResult(s)
			if !result.IsError || len(result.Content) != 1 {
				t.Fatalf("refusal shape = %+v", result)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &payload); err != nil {
				t.Fatal(err)
			}
			remedy := "The executable was replaced after startup; restart the daemon to load it."
			if state == "unverifiable" {
				remedy = "Rebuild from a clean committed tree before restarting."
			}
			want := map[string]any{
				"error": "daemon_stale", "message": fmt.Sprintf("weft daemon is stale: freshness=%s reason=%s; binary modified 2026-09-20T16:00:03Z, watcher started 2026-09-20T16:00:00Z. %s Fully exit and relaunch your MCP client to pick up the new build.", state, s.reason, remedy),
				"binary_modtime": "2026-09-20T16:00:03Z", "daemon_started": "2026-09-20T16:00:00Z",
				"recovery_action": remedy + " Fully exit and relaunch your MCP client (do not just /mcp reconnect — the daemon process must die and respawn)",
				"freshness":       state, "reason": s.reason, "evaluation_mode": "source", "binary_path": "/fixture/weft", "source_root": "/fixture/source", "build_revision": "aaa", "source_revision": "bbb", "build_modified": true, "checked_at": "2026-09-20T16:01:00Z", "pid": float64(os.Getpid()),
			}
			f := assertFreshness(t, result, state)
			for _, k := range []string{"freshness", "reason", "evaluation_mode", "binary_path", "binary_modtime", "daemon_started", "checked_at", "pid"} {
				if f[k] != want[k] {
					t.Errorf("nested %s = %v, want %v", k, f[k], want[k])
				}
			}
			delete(payload, "daemon_freshness")
			if !reflect.DeepEqual(payload, want) {
				t.Fatalf("legacy fields changed:\ngot %#v\nwant %#v", payload, want)
			}
		})
	}
}

func TestDaemonFreshness_PreservesContent(t *testing.T) {
	cases := map[string]*gomcp.CallToolResult{
		"large integer JSON": gomcp.NewToolResultText(`{"id":9007199254740993123}`),
		"non JSON":           gomcp.NewToolResultText("plain body\n"), "empty text": gomcp.NewToolResultText(""),
		"nil content": {}, "empty content": {Content: []gomcp.Content{}}, "nil result": nil,
		"multiple":       {Content: []gomcp.Content{gomcp.TextContent{Type: "text", Text: "first"}, gomcp.TextContent{Type: "text", Text: "second"}}},
		"image resource": {Content: []gomcp.Content{gomcp.ImageContent{Type: "image", Data: "AA==", MIMEType: "image/png"}, gomcp.EmbeddedResource{Type: "resource", Resource: gomcp.TextResourceContents{URI: "fixture://body", Text: "resource body"}}}},
		"tool error":     gomcp.NewToolResultError("failure"),
	}
	for name, original := range cases {
		t.Run(name, func(t *testing.T) {
			var before []byte
			n := 0
			if original != nil {
				original.Meta = map[string]any{"fixture": "preserve"}
				// A spare slot makes accidental append into the caller's backing array observable.
				if original.Content != nil {
					contents := make([]gomcp.Content, len(original.Content), len(original.Content)+1)
					copy(contents, original.Content)
					original.Content = contents
				}
				n = len(original.Content)
				before, _ = json.Marshal(original)
			}
			tool := staticTextTool{name: "plain"}
			result, err := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) { return original, nil }, nil)(context.Background(), gomcp.CallToolRequest{})
			if err != nil {
				t.Fatal(err)
			}
			assertFreshness(t, result, "disabled")
			if len(result.Content) != n+1 {
				t.Fatalf("content count = %d, want %d", len(result.Content), n+1)
			}
			if original != nil {
				after, _ := json.Marshal(original)
				if string(before) != string(after) || (original.Content != nil && original.Content[:n+1][n] != nil) {
					t.Fatal("original result mutated")
				}
				if result == original || result.IsError != original.IsError || !reflect.DeepEqual(result.Meta, original.Meta) || (n > 0 && !reflect.DeepEqual(result.Content[:n], original.Content)) {
					t.Fatal("original content/metadata/error not preserved")
				}
			}
		})
	}
}

func TestDaemonFreshness_HandlerErrorPassThrough(t *testing.T) {
	for _, original := range []*gomcp.CallToolResult{nil, gomcp.NewToolResultText("body")} {
		sentinel := errors.New("exact failure\nbytes")
		before, _ := json.Marshal(original)
		tool := staticTextTool{name: "plain"}
		result, err := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) { return original, sentinel }, nil)(context.Background(), gomcp.CallToolRequest{})
		after, _ := json.Marshal(result)
		if err != sentinel || err.Error() != sentinel.Error() || result != original || string(before) != string(after) {
			t.Fatal("Go error or accompanying result changed")
		}
	}
}

func TestDaemonFreshness_CompositionAndRegistration(t *testing.T) {
	t.Setenv(EnvDisableStalenessCheck, "1")
	installCapabilityGatingManifestForTest(t, BuildCapabilityGatingManifest(&plugin.PluginVocabularyMetadata{ActionCapabilities: map[string]string{"hybrid.open": "", "hybrid.locked": "hybrid:admin"}}))
	for _, mode := range []string{"register", "filtered", "refresh"} {
		t.Run(mode, func(t *testing.T) {
			tool := &actionGateRecordingTool{name: "hybrid", actions: []string{"open", "locked"}}
			s := server.NewMCPServer("fixture", "test")
			reg := capability.New()
			switch mode {
			case "register":
				Register(s, tool)
			case "filtered":
				registerFilteredByCapabilities(s, []Tool{tool}, reg, nil)
			case "refresh":
				registerFilteredByCapabilities(s, []Tool{tool}, reg, nil)
				refreshToolsByCapabilities(s, []Tool{tool}, reg, nil)
			}
			for _, action := range []string{"open", "locked"} {
				raw := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hybrid","arguments":{"action":%q}}}`, action)
				message := s.HandleMessage(context.Background(), json.RawMessage(raw))
				response, ok := message.(gomcp.JSONRPCResponse)
				if !ok {
					t.Fatalf("response = %#v", message)
				}
				result, ok := response.Result.(gomcp.CallToolResult)
				if !ok {
					t.Fatalf("result = %#v", response.Result)
				}
				assertFreshness(t, &result, "disabled")
				if result.IsError != (action == "locked") {
					t.Fatalf("action %s isError=%t", action, result.IsError)
				}
			}
			if tool.calls != 1 {
				t.Fatalf("dispatch calls=%d", tool.calls)
			}
		})
	}
	t.Run("stale bypasses inner decorators", func(t *testing.T) {
		w := &staleBinaryWatcher{enabled: true, deps: stalenessDeps{now: time.Now}, lastCheck: time.Now(), cached: stalenessStatus{freshness: "stale", reason: "binary_rebuilt_after_start"}}
		tool := &actionGateRecordingTool{name: "tasks", actions: []string{"list"}}
		counter := &freshnessInnerProbe{t: t}
		result, err := composeToolHandlerDecorators(tool, counter, counter, w, capability.New())(context.Background(), callToolRequest("tasks", "list"))
		if err != nil || !result.IsError || tool.calls != 0 {
			t.Fatalf("guard bypass: result=%+v err=%v calls=%d", result, err, tool.calls)
		}
		assertFreshness(t, result, "stale")
	})
}

type freshnessInnerProbe struct{ t *testing.T }

func (p *freshnessInnerProbe) Snapshot(context.Context) WorkerLaneSnapshot {
	p.t.Error("stale reached snapshotter")
	return WorkerLaneSnapshot{}
}
func (p *freshnessInnerProbe) CountPendingEscalations(context.Context) (int, error) {
	p.t.Error("stale reached counter")
	return 0, nil
}

func TestDaemonFreshness_InFlightReplacement(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft")
	d := fixtureDeps(path)
	now := time.Now()
	d.now = func() time.Time { return now }
	stats := 0
	stat := d.stat
	d.stat = func(p string) (os.FileInfo, error) { stats++; return stat(p) }
	w := newStaleBinaryWatcherWithDeps(d)
	admitted := w.cached.checkedAt
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan *gomcp.CallToolResult, 1)
	calls := 0
	tool := staticTextTool{name: "blocking"}
	handler := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		close(entered)
		<-release
		return gomcp.NewToolResultText("finished work"), nil
	}, w)
	go func() {
		result, err := handler(context.Background(), gomcp.CallToolRequest{})
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	<-entered
	// Replace only an inert executable fixture, never a running process.
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if err := os.WriteFile(replacement, []byte("new bytes"), 0700); err != nil {
		t.Fatal(err)
	}
	modified := now.Add(3 * time.Second)
	if err := os.Chtimes(replacement, modified, modified); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	now = now.Add(stalenessCacheTTL + time.Second)
	close(release)
	result := <-done
	if result.IsError || result.Content[0].(gomcp.TextContent).Text != "finished work" {
		t.Fatal("in-flight result interrupted")
	}
	f := assertFreshness(t, result, "current")
	if f["checked_at"] != freshnessTimestamp(admitted) || stats != 1 {
		t.Fatalf("post-handler probe: envelope=%v stats=%d", f, stats)
	}
	// A separate continuation handler avoids blocking if the refusal predicate is mutated.
	next := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		return gomcp.NewToolResultText("unexpected dispatch"), nil
	}, w)
	result, err := next(context.Background(), gomcp.CallToolRequest{})
	t.Logf("observed=%s isError=%t handler_calls=%d", w.cached.freshness, result.IsError, calls)
	if err != nil || !result.IsError || calls != 1 {
		t.Fatalf("next call must refuse: err=%v isError=%t calls=%d", err, result.IsError, calls)
	}
	f = assertFreshness(t, result, "stale")
	if f["reason"] != "binary_rebuilt_after_start" || stats != 2 {
		t.Fatalf("replacement evidence=%v stats=%d", f, stats)
	}
}

func TestDaemonFreshness_DocsRemainLiveAndExact(t *testing.T) {
	tool := NewDocsTool("")
	path := filepath.Join(t.TempDir(), "live.md")
	const owner, topic, snapshot = "freshness-fixture", "freshness-live", "snapshot body\n"
	docs.RegisterPluginTopicWithSource(owner, topic, "fixture", snapshot, path, os.ReadFile)
	tool.AddPluginDocs([]PluginDoc{{PluginName: owner, Topic: topic, Content: snapshot, Path: path, ReadFile: os.ReadFile}})
	handler := composeToolHandlerDecorators(tool, nil, nil, nil, capability.New())
	for _, body := range []string{"initial body\n", "updated body\n", snapshot} {
		if body == snapshot {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{topic, owner + ":" + topic} {
			req := callToolRequest("docs", "get")
			req.Params.Arguments["topic"] = name
			result, err := handler(context.Background(), req)
			if err != nil || result.IsError || result.Content[0].(gomcp.TextContent).Text != body {
				t.Fatalf("live/fallback %s: result=%+v err=%v", name, result, err)
			}
			assertFreshness(t, result, "disabled")
		}
	}
	req := callToolRequest("docs", "get")
	req.Params.Arguments["topic"] = "platform-overview"
	original, err := tool.Handle(context.Background(), req)
	if err != nil || original.IsError {
		t.Fatalf("host topic: %v %+v", err, original)
	}
	result, err := handler(context.Background(), req)
	if err != nil || result.IsError || !reflect.DeepEqual(result.Content[:len(original.Content)], original.Content) {
		t.Fatal("host body bytes changed")
	}
	assertFreshness(t, result, "disabled")
}

func TestCurrencyScope_DistributionCurrent(t *testing.T) {
	s := stalenessStatus{freshness: "current", mode: "distribution", path: "/usr/local/bin/weft"}
	got := daemonFreshnessEnvelope(s, 1)
	if got.CurrencyScope != "image_identity" {
		t.Fatalf("currency_scope = %q, want image_identity", got.CurrencyScope)
	}
	if got.Reason != "" {
		t.Fatalf("reason = %q, want empty token", got.Reason)
	}
	if got.CurrencyNotice == "" {
		t.Fatal("currency_notice empty, want publication sentence")
	}
	if got.EvaluationMode != "distribution" {
		t.Fatalf("evaluation_mode = %q", got.EvaluationMode)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(struct {
		Freshness      string `json:"freshness"`
		Reason         string `json:"reason"`
		EvaluationMode string `json:"evaluation_mode"`
		BinaryPath     string `json:"binary_path"`
	}{got.Freshness, got.Reason, got.EvaluationMode, got.BinaryPath})
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Date(2026, 9, 20, 16, 0, 0, 0, time.UTC)
	doc := daemonFreshnessEnvelope(stalenessStatus{
		freshness: "current", mode: "distribution", path: "/example/weft",
		diskMod: stamp, startTime: stamp.Add(5 * time.Second), checkedAt: stamp.Add(5 * time.Second),
	}, 1234)
	docEncoded, err := json.Marshal(struct {
		Freshness daemonFreshness `json:"daemon_freshness"`
	}{doc})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DOC_EXAMPLE %s", docEncoded)
	t.Logf("BEFORE %s", before)
	t.Logf("AFTER %s", encoded)
	if got.CurrencyNotice != publicationWindowNotice {
		t.Fatalf("currency_notice = %q, want publication sentence", got.CurrencyNotice)
	}
}

func TestCurrencyNotice_SourceCurrentHasNoPublicationSentence(t *testing.T) {
	s := stalenessStatus{freshness: "current", mode: "source", path: "/fixture/weft"}
	got := daemonFreshnessEnvelope(s, 1)
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("AFTER %s", encoded)
	if got.CurrencyScope != "source_revision" || got.Reason != "" || got.CurrencyNotice != "" {
		t.Fatalf("source current scope=%q reason=%q notice=%q", got.CurrencyScope, got.Reason, got.CurrencyNotice)
	}
	if strings.Contains(string(encoded), publicationWindowNotice) || strings.Contains(string(encoded), "ci.yml") {
		t.Fatalf("source current acquired the publication sentence: %s", encoded)
	}
}

func TestCurrencyNotice_DisabledMakesNoCurrencyClaim(t *testing.T) {
	got := daemonFreshnessEnvelope(stalenessStatus{freshness: "disabled"}, 1)
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("AFTER disabled %s", encoded)
	if got.CurrencyScope != "not_assessed" || got.Reason != "staleness_check_disabled" || got.CurrencyNotice != "" || got.EvaluationMode != "disabled" {
		t.Fatalf("disabled scope=%q reason=%q notice=%q mode=%q", got.CurrencyScope, got.Reason, got.CurrencyNotice, got.EvaluationMode)
	}
	text := string(encoded)
	for _, forbidden := range []string{"image_identity", "source_revision", publicationWindowNotice, "ci.yml", "release.yml"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("disabled rendered a currency claim %q: %s", forbidden, text)
		}
	}
}

func TestCurrencyScope_RefusalEstablishesNothing(t *testing.T) {
	for _, s := range []stalenessStatus{
		{freshness: "stale", reason: "binary_rebuilt_after_start", mode: "source"},
		{freshness: "unverifiable", reason: "build_provenance_missing", mode: "source"},
		{freshness: "unverifiable", reason: "dirty_build", mode: "distribution"},
		{freshness: "stale", reason: "binary_rebuilt_after_start", mode: "distribution"},
	} {
		got := daemonFreshnessEnvelope(s, 1)
		if got.CurrencyScope != "not_assessed" {
			t.Fatalf("%s/%s currency_scope = %q, want not_assessed", s.freshness, s.mode, got.CurrencyScope)
		}
		if got.CurrencyNotice != "" {
			t.Fatalf("%s/%s currency_notice = %q, want empty", s.freshness, s.mode, got.CurrencyNotice)
		}
		if got.Reason != s.reason {
			t.Fatalf("reason = %q, want refusal token %q", got.Reason, s.reason)
		}
	}
}

func TestCurrencyScope_KeySetStable(t *testing.T) {
	cases := []stalenessStatus{
		{freshness: "current", mode: "source"},
		{freshness: "current", mode: "distribution"},
		{freshness: "disabled"},
		{freshness: "stale", reason: "binary_rebuilt_after_start", mode: "source"},
		{freshness: "unverifiable", reason: "dirty_build", mode: "distribution"},
	}
	var want map[string]struct{}
	for i, s := range cases {
		encoded, err := json.Marshal(daemonFreshnessEnvelope(s, 1))
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		keys := map[string]struct{}{}
		for k, v := range decoded {
			keys[k] = struct{}{}
			if k == "currency_scope" || k == "currency_notice" {
				if _, ok := v.(string); !ok {
					t.Fatalf("%s %s is %T, want string", s.freshness, k, v)
				}
			}
		}
		if _, ok := keys["currency_scope"]; !ok {
			t.Fatalf("%s/%s missing currency_scope", s.freshness, s.mode)
		}
		if _, ok := keys["currency_notice"]; !ok {
			t.Fatalf("%s/%s missing currency_notice", s.freshness, s.mode)
		}
		if i == 0 {
			want = keys
			continue
		}
		if !reflect.DeepEqual(keys, want) {
			t.Fatalf("key set for %s/%s = %v, want %v", s.freshness, s.mode, keys, want)
		}
	}
}

func TestStalenessRemedy_DefaultDoesNotImplyDistributionTracksMain(t *testing.T) {
	got := stalenessRemedy(stalenessStatus{reason: "some_future_token"})
	t.Logf("REMEDY %s", got)
	if !strings.Contains(got, "does not track main") || !strings.Contains(got, "v*") {
		t.Fatalf("default remedy = %q, want does-not-track-main clause", got)
	}
}
