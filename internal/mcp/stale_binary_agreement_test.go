package mcp

import (
	"context"
	"os"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

func TestStaleBinaryWatcher_DevelopmentDirtinessAgreement(t *testing.T) {
	for _, mode := range []string{"source", "release", "module"} {
		for _, tc := range []struct{ stamp, vcs, revision, freshness, reason string }{
			{"false", "false", "a", "current", ""},
			{"false", "true", "a", "unverifiable", "build_provenance_conflict"},
			{"true", "false", "a", "unverifiable", "build_provenance_conflict"},
			{"true", "true", "a", "unverifiable", "dirty_build"},
			{"false", "false", "b", "unverifiable", "build_provenance_conflict"},
			{"true", "true", "b", "unverifiable", "build_provenance_conflict"},
		} {
			t.Run(mode+"/"+tc.stamp+"/"+tc.vcs+"/"+tc.revision, func(t *testing.T) {
				enableStalenessGuard(t)
				d := fixtureDeps(writeFakeBinary(t, "weft"))
				d.revisionStamp, d.modifiedStamp = strings.Repeat("a", 40), tc.stamp
				d.buildInfo = func() (*debug.BuildInfo, bool) {
					b := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: strings.Repeat(tc.revision, 40)}, {Key: "vcs.modified", Value: tc.vcs}}}
					if mode == "module" {
						b.Main = debug.Module{Version: "v1.2.3", Sum: "h1:fixture"}
					}
					return b, true
				}
				if mode == "release" {
					d.releaseStamp = "release"
				}
				probes := 0
				git := d.git
				d.git = func(ctx context.Context, root string) (string, error) { probes++; return git(ctx, root) }
				w := newStaleBinaryWatcherWithDeps(d)
				s := w.status()
				if s.freshness != tc.freshness || s.reason != tc.reason {
					t.Fatalf("dirtiness authority matrix: stamp=%s vcs=%s: want %s/%s, got %s/%s", tc.stamp, tc.vcs, tc.freshness, tc.reason, s.freshness, s.reason)
				}
				if tc.reason == "build_provenance_conflict" && s.buildRevision != "" {
					t.Fatal("conflicting authorities must not resolve a revision")
				}
				if s.buildModified != (tc.stamp == "true" || tc.vcs == "true") {
					t.Fatal("conservative modified evidence lost")
				}
				wantProbes := 0
				if mode == "source" && tc.freshness == "current" {
					wantProbes = 1
				}
				if probes != wantProbes {
					t.Fatalf("source probes=%d, want %d", probes, wantProbes)
				}
				calls := 0
				tool := staticTextTool{name: "plain"}
				r, err := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
					calls++
					return gomcp.NewToolResultText("ok"), nil
				}, w)(context.Background(), gomcp.CallToolRequest{})
				wantCalls := 0
				if tc.freshness == "current" {
					wantCalls = 1
				}
				if err != nil || r.IsError != (wantCalls == 0) || calls != wantCalls {
					t.Fatalf("admission calls=%d want=%d err=%v", calls, wantCalls, err)
				}
				assertFreshness(t, r, tc.freshness)
			})
		}
	}
}

func TestStaleBinaryWatcher_OptOutRequiresExactOne(t *testing.T) {
	for _, value := range []string{"unset", "", "1", "0", "false", "true", "yes", " 1", "1 ", "TRUE"} {
		for _, missing := range []bool{false, true} {
			name := value + "/clean"
			if missing {
				name = value + "/missing"
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv(EnvDisableStalenessCheck, value)
				if value == "unset" {
					if err := os.Unsetenv(EnvDisableStalenessCheck); err != nil {
						t.Fatal(err)
					}
				}
				d := fixtureDeps(writeFakeBinary(t, "weft"))
				if missing {
					d.buildInfo = func() (*debug.BuildInfo, bool) { return nil, false }
				}
				w := newStaleBinaryWatcherWithDeps(d)
				if w.enabled != (value != "1") {
					t.Fatalf("opt-out value %q must keep freshness enforcement enabled unless exactly 1", value)
				}
				want, reason := "current", ""
				if missing {
					want, reason = "unverifiable", "build_provenance_missing"
				}
				if value == "1" {
					want, reason = "disabled", ""
				}
				if s := w.status(); s.freshness != want || s.reason != reason {
					t.Fatalf("opt-out verdict: %+v want %s/%s", s, want, reason)
				}
				calls := 0
				tool := staticTextTool{name: "plain"}
				r, err := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
					calls++
					return gomcp.NewToolResultText("ok"), nil
				}, w)(context.Background(), gomcp.CallToolRequest{})
				wantCalls := 1
				if want == "unverifiable" {
					wantCalls = 0
				}
				if err != nil || r.IsError != (wantCalls == 0) || calls != wantCalls {
					t.Fatalf("opt-out admission calls=%d want=%d err=%v", calls, wantCalls, err)
				}
				assertFreshness(t, r, want)
			})
		}
	}
}

func TestStaleBinaryWatcher_IsStaleTracksRefusal(t *testing.T) {
	for _, state := range []string{"current", "stale", "unverifiable", "disabled", "nil"} {
		t.Run(state, func(t *testing.T) {
			enableStalenessGuard(t)
			d := fixtureDeps(writeFakeBinary(t, "weft"))
			if state == "unverifiable" {
				d.buildInfo = func() (*debug.BuildInfo, bool) { return nil, false }
			}
			if state == "disabled" {
				t.Setenv(EnvDisableStalenessCheck, "1")
			}
			w := newStaleBinaryWatcherWithDeps(d)
			if state == "stale" {
				future := w.startTime.Add(3 * time.Second)
				if err := os.Chtimes(w.path, future, future); err != nil {
					t.Fatal(err)
				}
				w.lastCheck = time.Time{}
			}
			wantState := state
			if state == "nil" {
				w = nil
				wantState = "disabled"
			}
			if w.status().freshness != wantState {
				t.Fatalf("helper fixture: %+v", w.status())
			}
			if w.isStale() != (state == "stale" || state == "unverifiable") {
				t.Fatal("isStale test helper must include unverifiable refusal")
			}
		})
	}
}
