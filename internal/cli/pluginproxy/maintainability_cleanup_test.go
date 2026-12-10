package pluginproxy

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

// TestSortedUniqueOwners covers task-1 finding #4: a single plugin supplying
// multiple same-name, same-rank entries must not list its owner name more
// than once in the conflict log.
func TestSortedUniqueOwners(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{name: "nil", in: nil, want: nil},
		{name: "empty", in: []string{}, want: []string{}},
		{name: "dedup and sort", in: []string{"b", "a", "b", "a"}, want: []string{"a", "b"}},
		{name: "single owner repeated", in: []string{"weft-local", "weft-local"}, want: []string{"weft-local"}},
		{name: "already unique", in: []string{"alpha", "beta"}, want: []string{"alpha", "beta"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sortedUniqueOwners(tc.in)
			if len(tc.want) == 0 && len(got) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("sortedUniqueOwners(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestLogMergeOutcome covers task-1 finding #2: a zero-add merge must report
// the accurate reason. A bare tool is a deliberate skip; a registry-only
// refresh (the normal second-Register path) is a refresh, not an
// all-collided condition; and a merge that added subcommands logs nothing.
func TestLogMergeOutcome(t *testing.T) {
	bt := app.ActiveBundleTool{Name: "probe", OwnerPlugin: "owner"}
	cases := []struct {
		name        string
		outcome     mergeOutcome
		wantLogged  bool
		wantContain string
	}{
		{
			name:        "bare skip",
			outcome:     mergeOutcome{bare: true},
			wantLogged:  true,
			wantContain: "bare plugin command skipped",
		},
		{
			name:        "registry-only refresh",
			outcome:     mergeOutcome{refreshed: 2},
			wantLogged:  true,
			wantContain: "refreshed existing action routes",
		},
		{
			name:        "all collided",
			outcome:     mergeOutcome{},
			wantLogged:  true,
			wantContain: "all collided with existing subcommands",
		},
		{
			name:       "added subcommands logs nothing",
			outcome:    mergeOutcome{merged: 1},
			wantLogged: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(previous) })

			logMergeOutcome(bt, tc.outcome)

			out := logs.String()
			if !tc.wantLogged {
				if strings.TrimSpace(out) != "" {
					t.Fatalf("expected no log, got %q", out)
				}
				return
			}
			if !strings.Contains(out, tc.wantContain) {
				t.Fatalf("log = %q, want substring %q", out, tc.wantContain)
			}
		})
	}
}

// TestRegister_SecondRegisterRefreshLogsRefreshNotCollision is an end-to-end
// check for task-1 finding #2: re-registering the same tool (the two-phase
// init()+PersistentPreRunE refresh) must not emit the misleading
// "all collided" message — the routes were refreshed, not collided.
func TestRegister_SecondRegisterRefreshLogsRefreshNotCollision(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	tool := testToolWithActions("owner", 2, []string{"status"}, &fakeTransport{})
	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatalf("first Register: %v", err)
	}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	// Second Register with the same (already-registered) tool: every action
	// route is refreshed, none added.
	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatalf("second Register: %v", err)
	}

	out := logs.String()
	if strings.Contains(out, "all collided with existing subcommands") {
		t.Fatalf("refresh path emitted misleading all-collided log; logs=%s", out)
	}
	if !strings.Contains(out, "refreshed existing action routes") {
		t.Fatalf("refresh path did not emit refresh log; logs=%s", out)
	}
}
