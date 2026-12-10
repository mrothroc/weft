package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

func TestStaleBinaryWatcher_NotStaleWhenBinaryUnchanged(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))
	if !w.enabled {
		t.Fatalf("watcher should be enabled")
	}
	if w.isStale() || w.status().freshness != "current" {
		t.Fatalf("expected current without refusal immediately after creation")
	}
}

func TestStaleBinaryWatcher_DetectsModtimeBeyondTolerance(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))

	// Bump the file's modtime forward beyond the tolerance window so the
	// watcher is forced to flag it as stale.
	future := w.startTime.Add(stalenessTimeTolerance + time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	// Bypass the 30s TTL cache by clearing the last-check timestamp.
	w.mu.Lock()
	w.lastCheck = time.Time{}
	w.mu.Unlock()

	if !w.isStale() || w.status().freshness != "stale" || w.status().reason != "binary_rebuilt_after_start" {
		t.Fatalf("expected stale refusal after modtime bump beyond tolerance")
	}
}

func TestStaleBinaryWatcher_TolerancePreventsClockSkewFalsePositive(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))

	// Bump the file's modtime forward but stay strictly inside the
	// tolerance window — must still report not stale.
	withinTolerance := w.startTime.Add(stalenessTimeTolerance - 500*time.Millisecond)
	if err := os.Chtimes(path, withinTolerance, withinTolerance); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	w.mu.Lock()
	w.lastCheck = time.Time{}
	w.mu.Unlock()

	if w.isStale() || w.status().freshness != "current" {
		t.Fatalf("expected current without refusal within tolerance window")
	}
}

func TestStaleBinaryWatcher_RefusesWhenStatFails(t *testing.T) {
	enableStalenessGuard(t)
	w := newStaleBinaryWatcherForPath(filepath.Join(t.TempDir(), "missing-binary"))
	assertGuardRefusal(t, w, "unverifiable", "executable_unavailable")
}

func TestStaleBinaryWatcher_DisabledWhenEnvOptOutSet(t *testing.T) {
	t.Setenv(EnvDisableStalenessCheck, "1")
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))
	if w.enabled {
		t.Fatalf("watcher should be disabled when %s is set", EnvDisableStalenessCheck)
	}
	if w.isStale() || w.status().freshness != "disabled" {
		t.Fatalf("disabled watcher must not refuse")
	}
}

func TestStaleBinaryWatcher_TTLCacheBoundsStatCalls(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))

	// First call populates the cache as not-stale.
	if w.isStale() || w.status().freshness != "current" {
		t.Fatalf("expected current without refusal")
	}

	// Bump modtime beyond tolerance — but because the TTL cache is still
	// valid, the watcher should keep reporting not-stale until the TTL
	// expires (or until the test forces a re-check by clearing lastCheck).
	future := w.startTime.Add(stalenessTimeTolerance + time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if w.isStale() || w.status().freshness != "current" {
		t.Fatalf("expected cached current verdict without refusal within TTL")
	}

	// Force cache expiry and verify the watcher now detects the new mtime.
	w.mu.Lock()
	w.lastCheck = time.Time{}
	w.mu.Unlock()
	if !w.isStale() || w.status().freshness != "stale" || w.status().reason != "binary_rebuilt_after_start" {
		t.Fatalf("expected stale refusal after TTL expiry")
	}
}

func TestWrapToolHandlerWithStaleBinaryHardFail_ServesNormallyWhenFresh(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))
	tool := staticTextTool{name: "plain", text: `{"status":"ok"}`}
	handler := wrapToolHandlerWithStaleBinaryHardFail(tool, tool.Handle, w)

	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if result.IsError {
		t.Fatalf("expected non-error result when binary is fresh")
	}
	assertFreshness(t, result, "current")
	text := result.Content[0].(gomcp.TextContent).Text
	if text != `{"status":"ok"}` {
		t.Fatalf("expected handler payload to pass through unchanged, got %s", text)
	}
}

func TestWrapToolHandlerWithStaleBinaryHardFail_RefusesWhenStale(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))

	innerCalls := 0
	inner := func(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		innerCalls++
		return gomcp.NewToolResultText(`{"status":"ok"}`), nil
	}
	tool := staticTextTool{name: "plain", text: `{"status":"ok"}`}
	handler := wrapToolHandlerWithStaleBinaryHardFail(tool, inner, w)

	// Bump modtime beyond tolerance + reset cache so the watcher flags it.
	future := w.startTime.Add(stalenessTimeTolerance + time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	w.mu.Lock()
	w.lastCheck = time.Time{}
	w.mu.Unlock()

	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if innerCalls != 0 {
		t.Fatalf("inner handler should NOT be called when daemon is stale (called %d times)", innerCalls)
	}
	if !result.IsError {
		t.Fatalf("expected IsError result when daemon is stale")
	}

	text := result.Content[0].(gomcp.TextContent).Text
	var payload struct {
		Error          string `json:"error"`
		Message        string `json:"message"`
		BinaryModtime  string `json:"binary_modtime"`
		DaemonStarted  string `json:"daemon_started"`
		RecoveryAction string `json:"recovery_action"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("unmarshal hard-fail body: %v\nraw: %s", err, text)
	}
	if payload.Error != "daemon_stale" {
		t.Fatalf("error code = %q, want daemon_stale", payload.Error)
	}
	if !strings.Contains(payload.Message, "weft daemon is stale") {
		t.Fatalf("message missing structural marker: %q", payload.Message)
	}
	if !strings.Contains(payload.Message, "Fully exit and relaunch your MCP client") {
		t.Fatalf("message missing recovery instruction: %q", payload.Message)
	}
	if payload.BinaryModtime == "" || payload.DaemonStarted == "" {
		t.Fatalf("expected both timestamps in payload, got %+v", payload)
	}
	if !strings.Contains(payload.RecoveryAction, "/mcp reconnect") {
		t.Fatalf("recovery_action missing /mcp clarification: %q", payload.RecoveryAction)
	}
}

func TestWrapToolHandlerWithStaleBinaryHardFail_EnvOptOutKeepsServing(t *testing.T) {
	t.Setenv(EnvDisableStalenessCheck, "1")
	path := writeFakeBinary(t, "weft-fake")
	w := newStaleBinaryWatcherWithDeps(fixtureDeps(path))
	if w.enabled {
		t.Fatalf("watcher should be disabled when env opt-out is set")
	}

	innerCalls := 0
	inner := func(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		innerCalls++
		return gomcp.NewToolResultText(`{"status":"ok"}`), nil
	}
	tool := staticTextTool{name: "plain", text: `{"status":"ok"}`}
	handler := wrapToolHandlerWithStaleBinaryHardFail(tool, inner, w)

	// Bump modtime — under the env opt-out the watcher must still allow
	// the call through, since dev sessions (e.g. `go run`) deliberately
	// have a binary path that does not match the running process.
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if innerCalls != 1 {
		t.Fatalf("inner handler should be invoked under env opt-out (called %d times)", innerCalls)
	}
	if result.IsError {
		t.Fatalf("expected non-error result under env opt-out, got IsError")
	}
	assertFreshness(t, result, "disabled")
}

func TestStalenessHardFailResult_IncludesBothTimestamps(t *testing.T) {
	disk := time.Date(2026, 5, 22, 12, 34, 0, 0, time.UTC)
	start := time.Date(2026, 5, 22, 9, 0, 0, 0, time.UTC)
	result := stalenessHardFailResult(stalenessStatus{
		freshness: "stale",
		diskMod:   disk,
		startTime: start,
	})
	if !result.IsError {
		t.Fatalf("expected IsError true")
	}
	assertFreshness(t, result, "stale")
	var fields map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["binary_modtime"] != "2026-05-22T12:34:00Z" || fields["daemon_started"] != "2026-05-22T09:00:00Z" {
		t.Fatalf("timestamp fields: %v", fields)
	}
	text := result.Content[0].(gomcp.TextContent).Text
	if !strings.Contains(text, disk.Format(time.RFC3339)) {
		t.Fatalf("expected binary modtime in payload, got %s", text)
	}
	if !strings.Contains(text, start.Format(time.RFC3339)) {
		t.Fatalf("expected daemon start time in payload, got %s", text)
	}
}

func writeFakeBinary(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho fake\n"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	return path
}

func TestStaleBinaryWatcher_DevelopmentAuthorityMatrix(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	vcs := func(rev, modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified}}
	}
	cases := []struct {
		name, revision, modified string
		settings                 []debug.BuildSetting
		freshness, reason        string
	}{
		{"LinkerOnlyAdmission", a, "false", nil, "current", ""},
		{"both agree", a, "false", vcs(a, "false"), "current", ""},
		{"both conflict", a, "false", vcs(b, "false"), "unverifiable", "build_provenance_conflict"},
		{"neither", "", "", nil, "unverifiable", "build_provenance_missing"},
		{"legacy clean", "", "", vcs(a, "false"), "current", ""},
		{"legacy dirty", "", "", vcs(a, "true"), "unverifiable", "dirty_build"},
		{"legacy unknown modified", "", "", vcs(a, "unknown"), "current", ""},
		{"legacy partial", "", "", vcs("", "false"), "unverifiable", "build_provenance_missing"},
		{"linker dirty", a, "true", nil, "unverifiable", "dirty_build"},
		// The same matrix already ranks "authorities disagree" above "dirty" for the
		// REVISION axis ("conflict before dirty"). Fix (1) extends that established
		// precedent to the DIRTINESS axis; it does not invent a new policy.
		{"linker dirty vcs clean", a, "true", vcs(a, "false"), "unverifiable", "build_provenance_conflict"},
		{"linker clean vcs dirty", a, "false", vcs(a, "true"), "unverifiable", "build_provenance_conflict"},
		{"both dirty", a, "true", vcs(a, "true"), "unverifiable", "dirty_build"},
		{"conflict before dirty", a, "true", vcs(b, "true"), "unverifiable", "build_provenance_conflict"},
		{"missing linker modified", a, "", nil, "unverifiable", "build_provenance_invalid"},
		{"unknown linker modified", a, "unknown", nil, "unverifiable", "build_provenance_invalid"},
		{"orphan modified", "", "false", nil, "unverifiable", "build_provenance_invalid"},
		{"uppercase revision", strings.ToUpper(a), "false", vcs(a, "false"), "unverifiable", "build_provenance_invalid"},
		{"short revision", "abc", "false", nil, "unverifiable", "build_provenance_invalid"},
		{"both invalid", "abc", "false", vcs("", "unknown"), "unverifiable", "build_provenance_invalid"},
		{"legacy missing modified", "", "", vcs(a, "false")[:2], "current", ""},
		{"invalid identity dirty legacy", "", "", vcs("", "true"), "unverifiable", "build_provenance_missing"},
		{"nonhex revision", strings.Repeat("z", 40), "false", nil, "unverifiable", "build_provenance_invalid"},
		{"whitespace revision", a + " ", "false", nil, "unverifiable", "build_provenance_invalid"},
		{"partial vcs", a, "false", vcs("", "false"), "unverifiable", "build_provenance_invalid"},
		{"vcs unknown modified", a, "false", vcs(a, "unknown"), "unverifiable", "build_provenance_invalid"},
		{"vcs missing modified", a, "false", vcs(a, "false")[:2], "unverifiable", "build_provenance_invalid"},
		{"duplicate identity", a, "false", append(vcs(a, "false"), debug.BuildSetting{Key: "vcs.revision", Value: b}), "unverifiable", "build_provenance_invalid"},
		{"duplicate modified", a, "false", append(vcs(a, "false"), debug.BuildSetting{Key: "vcs.modified", Value: "true"}), "unverifiable", "build_provenance_invalid"},
		{"identical duplicate", a, "false", append(vcs(a, "false"), debug.BuildSetting{Key: "vcs.revision", Value: a}), "current", ""},
		{"sha256 linker only", strings.Repeat("a", 64), "false", nil, "current", ""},
		{"unsupported vcs", a, "false", []debug.BuildSetting{{Key: "vcs", Value: "hg"}}, "unverifiable", "build_provenance_invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"source", "release", "module"} {
				t.Run(mode, func(t *testing.T) {
					enableStalenessGuard(t)
					path := writeFakeBinary(t, "weft")
					d := fixtureDeps(path)
					d.revisionStamp, d.modifiedStamp = tc.revision, tc.modified
					d.buildInfo = func() (*debug.BuildInfo, bool) {
						info := &debug.BuildInfo{Settings: tc.settings}
						if mode == "module" {
							info.Main = debug.Module{Version: "v1.2.3", Sum: "h1:fixture"}
						}
						return info, true
					}
					if mode == "release" {
						d.releaseStamp = "release"
					}
					d.git = func(_ context.Context, root string) (string, error) {
						if mode != "source" {
							t.Fatal("distribution probed source")
						}
						rev := a
						if len(tc.revision) == 64 {
							rev = tc.revision
						}
						return rev + "\n" + root + "\n", nil
					}
					want, reason := tc.freshness, tc.reason
					if mode != "source" && reason == "build_provenance_missing" {
						want, reason = "current", ""
						for _, setting := range tc.settings {
							if setting.Key == "vcs.modified" && setting.Value == "true" {
								want, reason = "unverifiable", "dirty_build"
							}
						}
					}
					w := newStaleBinaryWatcherWithDeps(d)
					if want != "current" {
						assertGuardRefusal(t, w, want, reason)
						if strings.HasPrefix(reason, "build_provenance_") && tc.revision != "" && w.status().buildRevision != "" {
							t.Fatal("unresolved revision exposed")
						}
						return
					}
					tool := staticTextTool{name: "plain", text: "ok"}
					r, err := wrapToolHandlerWithStaleBinaryHardFail(tool, tool.Handle, w)(context.Background(), gomcp.CallToolRequest{})
					if s := w.status(); s.freshness != want || s.reason != reason || err != nil || r.IsError {
						t.Fatalf("admission failed: %+v err=%v", s, err)
					}
					assertFreshness(t, r, "current")
				})
			}
		})
	}
}

func TestStaleBinaryWatcher_DevelopmentRevisionConflict(t *testing.T) {
	for _, distribution := range []bool{false, true} {
		t.Run(map[bool]string{false: "source", true: "distribution"}[distribution], func(t *testing.T) {
			enableStalenessGuard(t)
			d := fixtureDeps(writeFakeBinary(t, "weft"))
			d.revisionStamp, d.modifiedStamp = strings.Repeat("b", 40), "false"
			if distribution {
				d.releaseStamp = "release"
			}
			w := newStaleBinaryWatcherWithDeps(d)
			if s := w.status(); s.freshness != "unverifiable" || s.reason != "build_provenance_conflict" {
				t.Fatalf("revision conflict admitted: want unverifiable/build_provenance_conflict, got %s/%s", s.freshness, s.reason)
			}
			assertGuardRefusal(t, w, "unverifiable", "build_provenance_conflict")
		})
	}
}

func TestStaleBinaryWatcher_DevelopmentReplacementPrecedence(t *testing.T) {
	for _, revision := range []string{"invalid", strings.Repeat("b", 40)} {
		t.Run(revision, func(t *testing.T) {
			enableStalenessGuard(t)
			path := writeFakeBinary(t, "weft")
			d := fixtureDeps(path)
			d.revisionStamp, d.modifiedStamp = revision, "false"
			d.releaseStamp = "release"
			w := newStaleBinaryWatcherWithDeps(d)
			future := w.startTime.Add(3 * time.Second)
			if err := os.Chtimes(path, future, future); err != nil {
				t.Fatal(err)
			}
			w.lastCheck = time.Time{}
			assertGuardRefusal(t, w, "stale", "binary_rebuilt_after_start")
		})
	}
}

func TestStalenessHardFailResult_DevelopmentProvenanceRemedies(t *testing.T) {
	for _, reason := range []string{"build_provenance_conflict", "build_provenance_invalid"} {
		t.Run(reason, func(t *testing.T) {
			result := stalenessHardFailResult(stalenessStatus{freshness: "unverifiable", reason: reason})
			var payload map[string]any
			if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &payload); err != nil {
				t.Fatal(err)
			}
			if reason == "build_provenance_conflict" {
				for _, field := range []string{"message", "recovery_action"} {
					if !strings.Contains(payload[field].(string), "revision or dirtiness") {
						t.Fatalf("conflict remedy must cover revision or dirtiness: %s", payload[field])
					}
				}
			}
			f := assertFreshness(t, result, "unverifiable")
			if payload["reason"] != reason || f["reason"] != reason || !strings.Contains(payload["recovery_action"].(string), "make build") {
				t.Fatalf("missing remedy: %v", payload)
			}
		})
	}
}
