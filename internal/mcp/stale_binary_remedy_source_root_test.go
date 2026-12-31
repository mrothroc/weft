package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/freshness"
)

// sourceRootUnknownRefusal drives the REAL freshness path for a build with no
// compiled source location (a -trimpath build: the existing "trimpath is not
// release" fixture) and returns the status and the refusal payload.
func sourceRootUnknownRefusal(t *testing.T) (stalenessStatus, map[string]any) {
	t.Helper()
	d := fixtureDeps(writeFakeBinary(t, "weft"))
	d.sourceLocation = func() string { return "wefthq.dev/weft/internal/mcp/stale_binary_provenance.go" }
	enableStalenessGuard(t)
	w := newStaleBinaryWatcherWithDeps(d)
	calls := 0
	result, err := wrapToolHandlerWithStaleBinaryHardFail(staticTextTool{name: "plain"}, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		return gomcp.NewToolResultText("ok"), nil
	}, w)(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	s := w.status()
	if s.freshness != "unverifiable" || s.reason != string(freshness.ReasonSourceRootUnknown) || !result.IsError || calls != 0 {
		t.Fatalf("want a source_root_unknown refusal with zero inner calls; got %+v calls=%d", s, calls)
	}
	if s.sourceRoot != "" {
		t.Fatalf("this fixture must have an unknown source root by construction, got %q", s.sourceRoot)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["reason"] != string(freshness.ReasonSourceRootUnknown) || payload["source_root"] != "" {
		t.Fatalf("refusal payload must carry the unknown source root: %v", payload)
	}
	return s, payload
}

// TestStalenessRemedy_SourceRootUnknownNamesActionableRecovery pins the remedy
// for the one reason whose source root is empty BY CONSTRUCTION. The old shared
// arm rendered "Restore the recorded source checkout \"\" ...", which asks the
// operator to restore a path that was never recorded and cannot be acted on.
// The replacement must name what can actually be done: rebuild without
// -trimpath from a clean committed checkout, install an affirmatively
// identified distribution build, or opt out for a deliberately unverifiable dev
// session.
func TestStalenessRemedy_SourceRootUnknownNamesActionableRecovery(t *testing.T) {
	s, payload := sourceRootUnknownRefusal(t)
	remedy := stalenessRemedy(s)
	t.Logf("RECOVERY_ACTION %s", payload["recovery_action"])
	if strings.Contains(remedy, `""`) {
		t.Fatalf("source_root_unknown remedy still quotes an empty path: %q", remedy)
	}
	for _, want := range []string{"-trimpath", "make build", EnvDisableStalenessCheck} {
		if !strings.Contains(remedy, want) {
			t.Fatalf("source_root_unknown remedy must name %q, got %q", want, remedy)
		}
	}
	if strings.Contains(payload["message"].(string), `checkout ""`) {
		t.Fatalf("refusal message still quotes an empty path: %v", payload["message"])
	}
	if got, want := payload["recovery_action"], remedy+" Fully exit and relaunch your MCP client (do not just /mcp reconnect — the daemon process must die and respawn)"; got != want {
		t.Fatalf("recovery_action = %v, want %v", got, want)
	}
}

func TestStalenessRemedy_PathBearingReasons(t *testing.T) {
	s := stalenessStatus{path: "/fixture/weft", sourceRoot: "/fixture/src", reason: string(freshness.ReasonSourceRepositoryInvalid)}
	const want = "Restore the recorded source checkout %q or rebuild from its intended checkout; use a distribution build when source is unavailable."
	if got, expected := stalenessRemedy(s), fmt.Sprintf(want, s.sourceRoot); got != expected {
		t.Fatalf("got %q want %q", got, expected)
	}
	s.reason = string(freshness.ReasonSourceMissing)
	s.commonDir = "/fixture/main/.git"
	var body map[string]any
	if err := json.Unmarshal([]byte(stalenessHardFailResult(s).Content[0].(gomcp.TextContent).Text), &body); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"message", "recovery_action"} {
		for _, part := range []string{s.path, s.sourceRoot, s.commonDir, "linked worktrees", "HEAD", "make install", "Fully exit"} {
			if !strings.Contains(body[key].(string), part) {
				t.Errorf("%s lacks %q: %v", key, part, body)
			}
		}
	}
}
