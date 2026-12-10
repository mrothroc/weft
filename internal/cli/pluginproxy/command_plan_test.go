package pluginproxy

import (
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

func TestResolveCommandPlan(t *testing.T) {
	existing := &cobra.Command{Use: "status"}
	replacement := &cobra.Command{Use: "status"}

	ownerA := app.ActiveBundleTool{Name: "probe", OwnerPlugin: "owner-a", SourceRank: 2}
	ownerB := app.ActiveBundleTool{Name: "probe", OwnerPlugin: "owner-b", SourceRank: 2}
	high := app.ActiveBundleTool{Name: "probe", OwnerPlugin: "high", SourceRank: 3}
	low := app.ActiveBundleTool{Name: "probe", OwnerPlugin: "low", SourceRank: 1}

	tests := []struct {
		name        string
		bt          app.ActiveBundleTool
		sub         *cobra.Command
		children    map[string]*cobra.Command
		routes      map[string]registeredActionTool
		dropped     map[string]int
		wantOp      commandPlanOp
		wantReason  commandPlanSkipReason
		wantCurrent *cobra.Command
	}{
		{
			name:   "add",
			bt:     high,
			sub:    replacement,
			wantOp: addOp,
		},
		{
			name:     "skip lower rank",
			bt:       low,
			sub:      replacement,
			children: map[string]*cobra.Command{"status": existing},
			routes: map[string]registeredActionTool{
				"status": {tool: high, command: existing},
			},
			wantOp:      skipOp,
			wantReason:  skipLowerRank,
			wantCurrent: existing,
		},
		{
			name:     "replace higher rank",
			bt:       high,
			sub:      replacement,
			children: map[string]*cobra.Command{"status": existing},
			routes: map[string]registeredActionTool{
				"status": {tool: low, command: existing},
			},
			wantOp:      replaceOp,
			wantCurrent: existing,
		},
		{
			name:     "drop both same rank different owners",
			bt:       ownerB,
			sub:      replacement,
			children: map[string]*cobra.Command{"status": existing},
			routes: map[string]registeredActionTool{
				"status": {tool: ownerA, command: existing},
			},
			wantOp:      dropBothOp,
			wantCurrent: existing,
		},
		{
			name:     "same owner refreshes route",
			bt:       ownerA,
			sub:      replacement,
			children: map[string]*cobra.Command{"status": existing},
			routes: map[string]registeredActionTool{
				"status": {tool: ownerA, command: existing},
			},
			wantOp:      refreshRouteOp,
			wantCurrent: existing,
		},
		{
			name:       "dropped short circuit",
			bt:         low,
			sub:        replacement,
			dropped:    map[string]int{"status": 2},
			wantOp:     skipOp,
			wantReason: skipDroppedConflict,
		},
		{
			name:        "host collision skips",
			bt:          high,
			sub:         replacement,
			children:    map[string]*cobra.Command{"status": existing},
			wantOp:      skipOp,
			wantReason:  skipHostCollision,
			wantCurrent: existing,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := resolveCommandPlan(tt.bt, []*cobra.Command{tt.sub}, tt.children, tt.routes, tt.dropped)
			if len(plan) != 1 {
				t.Fatalf("plan length = %d, want 1", len(plan))
			}
			got := plan[0]
			if got.action != "status" {
				t.Fatalf("action = %q, want status", got.action)
			}
			if got.op != tt.wantOp {
				t.Fatalf("op = %v, want %v", got.op, tt.wantOp)
			}
			if got.skipReason != tt.wantReason {
				t.Fatalf("skipReason = %v, want %v", got.skipReason, tt.wantReason)
			}
			if got.current != tt.wantCurrent {
				t.Fatalf("current = %p, want %p", got.current, tt.wantCurrent)
			}
		})
	}
}
