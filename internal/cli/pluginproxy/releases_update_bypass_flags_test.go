// Regression coverage for the deploy-time code-review bypass surface on the
// generated `weft releases update` CLI.
//
// The release_shipped code-review gate documents an explicit operator bypass
// (allow_skip_code_review + operator + bypass_reason). The plugin handler has
// long accepted those wire params, but the proxy-generated CLI only exposed
// them once the published releases.json `update` branch declared them. These
// tests lock that surface in so a future schema edit can't silently drop the
// flags — which would make the bypass unreachable from the CLI (the only deploy
// path whose cwd the git_state subcheck reads from the operator's checkout).
package pluginproxy

import (
	"testing"
	"time"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
)

// runReleasesUpdate executes `releases update` and returns the arguments the
// proxy routed to the plugin (the captured tool envelope).
func runReleasesUpdate(t *testing.T, args ...string) map[string]any {
	t.Helper()
	return runWeftLocalUpdate(t, "releases", args...)
}

// TestReleasesUpdate_RegistersBypassFlags asserts the generated update
// subcommand exposes the operator bypass flags with the expected kinds.
func TestReleasesUpdate_RegistersBypassFlags(t *testing.T) {
	rawSchema := loadWeftLocalToolSchema(t, "releases")
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{{
		Name:          "releases",
		Description:   "Releases fixture",
		Schema:        mcp.FlattenPluginSchema(rawSchema),
		ActionSchemas: mcp.ActionSchemasByName(rawSchema),
		Component:     "tools",
		Timeout:       time.Second,
		OwnerPlugin:   "weft-local",
		Transport:     &fakeTransport{},
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	releases := childByName(root, "releases")
	if releases == nil {
		t.Fatal("missing releases command")
	}
	update := childByName(releases, "update")
	if update == nil {
		t.Fatal("missing releases update subcommand")
	}

	wantStringFlags := []string{"operator", "bypass-reason"}
	wantBoolFlags := []string{"allow-skip-code-review", "force"}
	for _, name := range wantStringFlags {
		flag := update.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("releases update missing --%s flag", name)
		}
		if flag.Value.Type() != "string" {
			t.Fatalf("--%s flag kind = %s, want string", name, flag.Value.Type())
		}
	}
	for _, name := range wantBoolFlags {
		flag := update.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("releases update missing --%s flag", name)
		}
		if flag.Value.Type() != "bool" {
			t.Fatalf("--%s flag kind = %s, want bool", name, flag.Value.Type())
		}
	}

	// --allow-retroactive-primer was RETIRED together with the deploy-gate
	// provenance subcheck it existed to bypass. Asserting its ABSENCE, rather
	// than merely dropping it from the want-list above, is deliberate: a
	// want-list only proves the flags it names are present, so a silent
	// reintroduction would go unnoticed.
	//
	// It also keeps the decision legible. The flag and the subcheck had to go
	// together, because the flag was the only way past a violation whose named
	// remedy — attaching a primer_ordering waiver to the work session — had no
	// reachable API. Re-adding the flag alone would restore a bypass for a
	// check that no longer exists.
	for _, retired := range []string{"allow-retroactive-primer"} {
		if flag := update.Flags().Lookup(retired); flag != nil {
			t.Errorf("--%s is registered again; it was retired with the provenance subcheck "+
				"and must not return without the check it bypassed", retired)
		}
	}
}

// TestReleasesUpdate_RoutesBypassParamsFlat asserts the bypass flags route to
// the plugin as flat top-level params (releases update has no update_fields
// nesting, matching the handler's updateReleaseParams), so the update handler's
// transition-intent decode sees them.
func TestReleasesUpdate_RoutesBypassParamsFlat(t *testing.T) {
	captured := runReleasesUpdate(t,
		"--id", "REL-1",
		"--status", "deployed",
		"--allow-skip-code-review",
		"--operator", "op-1",
		"--bypass-reason", "no code-review pipeline configured",
	)

	// --id is the CLI alias for the canonical --release-id, normalizing onto
	// the wire key release_id.
	if got := captured["release_id"]; got != "REL-1" {
		t.Fatalf("release_id = %v, want REL-1; captured=%#v", got, captured)
	}
	if got := captured["status"]; got != "deployed" {
		t.Fatalf("status = %v, want deployed; captured=%#v", got, captured)
	}
	if got := captured["allow_skip_code_review"]; got != true {
		t.Fatalf("allow_skip_code_review = %v, want true; captured=%#v", got, captured)
	}
	if got := captured["operator"]; got != "op-1" {
		t.Fatalf("operator = %v, want op-1; captured=%#v", got, captured)
	}
	if got := captured["bypass_reason"]; got != "no code-review pipeline configured" {
		t.Fatalf("bypass_reason = %v; captured=%#v", got, captured)
	}
	if _, nested := captured["update_fields"]; nested {
		t.Fatalf("releases update must route flat, not via update_fields: %#v", captured)
	}
}
