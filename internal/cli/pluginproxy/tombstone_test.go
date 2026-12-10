package pluginproxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

func blockingMetadata(name string) *app.BlockedTool {
	return &app.BlockedTool{Tool: name, RejectedPlugin: "project-provider", RejectedRank: 4, ServingPlugin: "bundled-provider", ServingRank: 1, SchemaPath: "schemas/probe.json", Reason: "schema unavailable", RejectedPluginPath: "/project/plugins/override"}
}

func assertRefusal(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected precedence inversion refusal")
	}
	for _, part := range []string{app.PrecedenceInversionCode, "project-provider", "rank 4", "bundled-provider", "rank 1", "schemas/probe.json", "schema unavailable", "Repair", "reload"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("refusal missing %q: %v", part, err)
		}
	}
}

func TestTombstone_ResolvedPointerRefusesAndUnrelatedTransportRemainsCallable(t *testing.T) {
	for _, action := range []bool{false, true} {
		t.Run(characterizationVariant(action), func(t *testing.T) {
			root, tool, args, calls := seedCallableCharacterizationTool(t, action)
			resolved, _, err := root.Find(args)
			if err != nil {
				t.Fatal(err)
			}
			otherCalls := 0
			other := testTool(bareSchema(), characterizationTransport(&otherCalls))
			other.Name = tool.Name + "-other"
			if err := Register(root, []app.ActiveBundleTool{other}); err != nil {
				t.Fatal(err)
			}
			assertCharacterizationCall(t, root, []string{other.Name}, &otherCalls, 1)
			blocked := tool
			blocked.Blocked = blockingMetadata(tool.Name)
			if err := Register(root, []app.ActiveBundleTool{blocked}); err != nil {
				t.Fatal(err)
			}
			assertRefusal(t, resolved.RunE(resolved, nil)) // exact pre-block pointer, both closure variants
			_, _, err = executeCommand(t, root, append(args, "--obsolete-flag=value")...)
			assertRefusal(t, err)
			if !strings.Contains(err.Error(), tool.Name) {
				t.Fatalf("tool missing: %v", err)
			}
			if *calls != 1 {
				t.Fatalf("blocked transport received %d calls; want only positive control", *calls)
			}
			assertCharacterizationCall(t, root, []string{other.Name}, &otherCalls, 2)
			// Omission is not repair. Re-registering other tools retains the refusal.
			if err := Register(root, []app.ActiveBundleTool{other}); err != nil {
				t.Fatal(err)
			}
			assertRefusal(t, resolved.RunE(resolved, nil))
			if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
				t.Fatal(err)
			}
			assertCharacterizationCall(t, root, args, calls, 2)
			Reset(root)
			if err := refuseBlockedTool(resolved, tool.Name); err != nil {
				t.Fatalf("Reset retained block: %v", err)
			}
		})
	}
}

func TestTombstone_HostStaticSubcommandRemainsCallable(t *testing.T) {
	for _, preexisting := range []bool{false, true} {
		t.Run(map[bool]string{false: "proxy-parent", true: "host-parent"}[preexisting], func(t *testing.T) {
			root := &cobra.Command{Use: "weft"}
			t.Cleanup(func() { Reset(root) })
			tool := testTool(actionSchema(), &fakeTransport{})
			tool.Name = "tombstone-host"
			staticCalls := 0
			static := &cobra.Command{Use: "local", RunE: func(*cobra.Command, []string) error { staticCalls++; return nil }}
			if preexisting {
				host := &cobra.Command{Use: tool.Name}
				host.AddCommand(static)
				root.AddCommand(host)
			} else {
				RegisterStaticSubcommand(tool.Name, static)
				t.Cleanup(func() {
					defaultRegistry.mu.Lock()
					delete(defaultRegistry.staticByParent, tool.Name)
					defaultRegistry.mu.Unlock()
				})
			}
			if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
				t.Fatal(err)
			}
			assertCharacterizationCall(t, root, []string{tool.Name, "local"}, &staticCalls, 1)
			tool.Blocked = blockingMetadata(tool.Name)
			for i := 0; i < 2; i++ {
				if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
					t.Fatal(err)
				}
				assertCharacterizationCall(t, root, []string{tool.Name, "local"}, &staticCalls, i+2)
				_, _, err := executeCommand(t, root, tool.Name, "status", "--old=value")
				assertRefusal(t, err)
			}
			tool.Blocked = nil
			if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
				t.Fatal(err)
			}
			assertCharacterizationCall(t, root, []string{tool.Name, "local"}, &staticCalls, 4)
		})
	}
}

func TestTombstone_RepeatedBlockPreservesWithdrawnActionsOnHost(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	t.Cleanup(func() { Reset(root) })
	host := &cobra.Command{Use: "old-actions"}
	root.AddCommand(host)
	tool := testTool(actionSchema(), &fakeTransport{})
	tool.Name = host.Name()
	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatal(err)
	}
	tool.Schema = bareSchema() // final fallback does not know the old action names
	tool.Blocked = blockingMetadata(tool.Name)
	for i := 0; i < 2; i++ {
		if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
			t.Fatal(err)
		}
		_, _, err := executeCommand(t, root, tool.Name, "status", "--obsolete=1")
		assertRefusal(t, err)
	}
}

// The CLI next_action must come from the BlockedTool's own remedy, so an
// inactive preferred owner is told to fix activation rather than to repair
// bundle assets it never failed to load.
func TestRefuseBlockedTool_NextActionComesFromRemedy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    app.BlockedToolKind
		want    []string
		notWant []string
	}{
		{name: "inactive plugin", kind: app.BlockedByInactivePlugin, want: []string{"activation", "restart"}, notWant: []string{"bundle assets"}},
		{name: "asset rejection", kind: app.BlockedByAssetRejection, want: []string{"bundle assets"}, notWant: []string{"activation"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
			t.Cleanup(func() { Reset(root) })
			tool := testTool(bareSchema(), &fakeTransport{})
			tool.Name = "tombstone-remedy"
			blocked := blockingMetadata(tool.Name)
			blocked.Kind = tc.kind
			tool.Blocked = blocked
			if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
				t.Fatalf("Register: %v", err)
			}

			_, stderr, err := executeCommand(t, root, tool.Name)
			if err == nil {
				t.Fatalf("expected refusal; stderr=%s", stderr)
			}
			var envelope struct {
				Code    string
				Details map[string]any
			}
			if json.Unmarshal([]byte(stderr), &envelope) != nil || envelope.Code != app.PrecedenceInversionCode {
				t.Fatalf("stderr is not the precedence envelope: %s", stderr)
			}
			next, _ := envelope.Details["next_action"].(string)
			if next == "" {
				t.Fatalf("next_action missing: %s", stderr)
			}
			if next != blocked.Remedy() {
				t.Errorf("next_action = %q, want Remedy() = %q", next, blocked.Remedy())
			}
			for _, want := range tc.want {
				if !strings.Contains(next, want) {
					t.Errorf("next_action missing %q: %s", want, next)
				}
			}
			for _, ban := range tc.notWant {
				if strings.Contains(next, ban) {
					t.Errorf("next_action must not contain %q: %s", ban, next)
				}
			}
		})
	}
}
