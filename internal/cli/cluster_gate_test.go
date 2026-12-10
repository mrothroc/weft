package cli

// cluster_gate_test.go is the mandatory capability-gating self-test. It proves
// that a cluster gated on a capability the active daemon provider does NOT
// advertise is (1) hidden from --help/completion and (2) rejected on direct
// invocation — and, critically, that the guard REJECTS AN OFFENDER: a no-op
// guard that let the command run would fail these tests. Every gate assertion
// drives the command THROUGH cobra (SetArgs + Execute), never by calling RunE
// directly, so the test exercises the real dispatch path.
//
// Run: go test ./internal/cli/ -run 'ClusterGate|CapabilityGate|DaemonClusterCap' -count=1

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// newCounterCmd builds a leaf command whose RunE increments *runs when invoked.
// A working gate must keep *runs at zero for an unadvertised command.
func newCounterCmd(name string, runs *int) *cobra.Command {
	return &cobra.Command{
		Use:           name,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			*runs++
			return nil
		},
	}
}

// execThroughCobra runs the given argument path against root via cobra's real
// dispatch and returns the resulting error.
func execThroughCobra(root *cobra.Command, args ...string) error {
	root.SetArgs(args)
	return root.Execute()
}

func TestClusterGate_UnadvertisedHidesAndErrors(t *testing.T) {
	var runs int
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	child := newCounterCmd("register", &runs)
	root.AddCommand(child)

	gateCommandOnCapability(child, "daemon:worker-operator", map[string]bool{})

	if !child.Hidden {
		t.Fatalf("gated-absent command must be Hidden (removed from --help), got Hidden=false")
	}
	err := execThroughCobra(root, "register")
	if err == nil {
		t.Fatalf("gated-absent command must ERROR on direct invocation, got nil")
	}
	if !strings.Contains(err.Error(), "unavailable: active daemon provider does not advertise daemon:worker-operator") {
		t.Fatalf("error must name the missing capability, got: %v", err)
	}
	if runs != 0 {
		t.Fatalf("gated command must NOT run its original RunE; runs=%d (a no-op guard would fail here)", runs)
	}
}

func TestClusterGate_AdvertisedPassesThrough(t *testing.T) {
	var runs int
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	child := newCounterCmd("register", &runs)
	root.AddCommand(child)

	gateCommandOnCapability(child, "daemon:worker-operator", map[string]bool{"daemon:worker-operator": true})

	if child.Hidden {
		t.Fatalf("advertised command must be visible, got Hidden=true")
	}
	if err := execThroughCobra(root, "register"); err != nil {
		t.Fatalf("advertised command must run, got error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("advertised command must run its original RunE exactly once, runs=%d", runs)
	}
}

// TestClusterGate_RejectsOffender is the offender test: in one tree, a gated
// command (unadvertised) MUST be rejected while an ungated control command MUST
// still run. This discriminating pair fails for any guard that always passes.
func TestClusterGate_RejectsOffender(t *testing.T) {
	var gatedRuns, controlRuns int
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	gated := newCounterCmd("register", &gatedRuns)
	control := newCounterCmd("status", &controlRuns)
	root.AddCommand(gated)
	root.AddCommand(control)

	// Register both through the public seam, but only "register" is gated on an
	// unadvertised capability; "status" carries no gate.
	gateCommandOnCapability(gated, "daemon:worker-operator", map[string]bool{})

	// The offender (gated, unadvertised) must be rejected.
	if err := execThroughCobra(root, "register"); err == nil {
		t.Fatalf("offender: gated-unadvertised command must be rejected, got nil error")
	}
	if gatedRuns != 0 {
		t.Fatalf("offender: gated command ran despite being unadvertised (runs=%d); guard does not reject", gatedRuns)
	}
	// The control (ungated) must still run — proving the guard discriminates and
	// is not simply blocking everything.
	if err := execThroughCobra(root, "status"); err != nil {
		t.Fatalf("control: ungated command must run, got error: %v", err)
	}
	if controlRuns != 1 {
		t.Fatalf("control: ungated command did not run (runs=%d)", controlRuns)
	}
}

func TestClusterGate_Idempotent(t *testing.T) {
	var runs int
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	child := newCounterCmd("register", &runs)
	root.AddCommand(child)

	// Double-apply unadvertised: exactly one wrapper, one error, no run.
	gateCommandOnCapability(child, "daemon:worker-operator", map[string]bool{})
	gateCommandOnCapability(child, "daemon:worker-operator", map[string]bool{})
	if err := execThroughCobra(root, "register"); err == nil || runs != 0 {
		t.Fatalf("double-gate unadvertised must still reject with no run; err=%v runs=%d", err, runs)
	}

	// Now advertise and re-apply: the original RunE must be restored (pass-through).
	gateCommandOnCapability(child, "daemon:worker-operator", map[string]bool{"daemon:worker-operator": true})
	if child.Hidden {
		t.Fatalf("re-gating with the capability advertised must un-hide the command")
	}
	if err := execThroughCobra(root, "register"); err != nil {
		t.Fatalf("restored command must run, got error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("restored command must run its original RunE exactly once, runs=%d", runs)
	}
}

// TestClusterGate_RestoresLegacyRun proves that a command wired with cobra's
// legacy Run signature (not RunE) is blocked while gated AND fully restored when
// the capability becomes advertised — i.e. the gate preserves BOTH handlers.
func TestClusterGate_RestoresLegacyRun(t *testing.T) {
	var runs int
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	child := &cobra.Command{
		Use:           "legacy",
		SilenceUsage:  true,
		SilenceErrors: true,
		Run:           func(cmd *cobra.Command, args []string) { runs++ },
	}
	root.AddCommand(child)

	// Gate away: the legacy Run must NOT execute.
	gateCommandOnCapability(child, "daemon:worker-operator", map[string]bool{})
	if err := execThroughCobra(root, "legacy"); err == nil || runs != 0 {
		t.Fatalf("gated legacy-Run command must be blocked; err=%v runs=%d", err, runs)
	}

	// Un-gate: the legacy Run must be restored and execute.
	gateCommandOnCapability(child, "daemon:worker-operator", map[string]bool{"daemon:worker-operator": true})
	if err := execThroughCobra(root, "legacy"); err != nil {
		t.Fatalf("restored legacy-Run command must run, got error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("restored legacy Run must execute exactly once, runs=%d (Run was dropped, not restored)", runs)
	}
}

func TestClusterGate_PruneFullyGatedParents(t *testing.T) {
	var runs int
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}

	// Parent whose only child is gated away -> parent must be hidden and error.
	fullyGated := &cobra.Command{Use: "worker", SilenceUsage: true, SilenceErrors: true}
	onlyChild := newCounterCmd("register", &runs)
	fullyGated.AddCommand(onlyChild)
	root.AddCommand(fullyGated)
	gateCommandOnCapability(onlyChild, "daemon:worker-operator", map[string]bool{})

	// Parent with one visible child -> parent stays visible.
	var visRuns int
	partial := &cobra.Command{Use: "scheduler", SilenceUsage: true, SilenceErrors: true}
	visibleChild := newCounterCmd("status", &visRuns)
	partial.AddCommand(visibleChild)
	root.AddCommand(partial)

	pruneFullyGatedParents(root)

	if !fullyGated.Hidden {
		t.Fatalf("parent whose every child is hidden must itself be hidden")
	}
	if err := execThroughCobra(root, "worker"); err == nil {
		t.Fatalf("bare fully-gated parent must error on invocation, got nil")
	}
	if partial.Hidden {
		t.Fatalf("parent with a visible child must stay visible")
	}
}

// --- Resolver tests -----------------------------------------------------------

func daemonManifest(name, source string, caps ...string) plugin.DiscoveredPlugin {
	decls := make([]plugin.CapabilityDecl, 0, len(caps))
	for _, c := range caps {
		decls = append(decls, plugin.CapabilityDecl{Name: c, Category: "worker", Trust: "local"})
	}
	return plugin.DiscoveredPlugin{
		Source: source,
		Manifest: &plugin.Manifest{
			Name: name,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": {Enabled: true, Capabilities: decls},
			}),
		},
	}
}

func TestDaemonClusterCap_LocalOnlyAdvertisesLifecycleAndFrontier(t *testing.T) {
	orig := clusterGateDiscoverManifests
	t.Cleanup(func() { clusterGateDiscoverManifests = orig })
	clusterGateDiscoverManifests = func(root string) []plugin.DiscoveredPlugin {
		return []plugin.DiscoveredPlugin{
			daemonManifest("weft-local", plugin.SourceEmbedded,
				"daemon:worker-lifecycle", "daemon:scheduler-frontier"),
		}
	}

	set := resolveDaemonClusterCapabilities("/x", nil)
	if !set["daemon:worker-lifecycle"] || !set["daemon:scheduler-frontier"] {
		t.Fatalf("local must advertise worker-lifecycle + scheduler-frontier, got %v", sortedCapabilityNames(set))
	}
	if set["daemon:worker-operator"] || set["daemon:worker-fleet"] {
		t.Fatalf("local must NOT advertise worker-operator/worker-fleet, got %v", sortedCapabilityNames(set))
	}
}

// TestDaemonClusterCap_CloudProviderWinsPrecedence synthesizes a fake
// cloud-capability manifest (the cloud daemon plugin ships from a separate repo) at a
// higher source rank and asserts it supersedes the embedded local provider —
// so cloud advertises worker-lifecycle + worker-fleet + worker-operator.
func TestDaemonClusterCap_CloudProviderWinsPrecedence(t *testing.T) {
	orig := clusterGateDiscoverManifests
	t.Cleanup(func() { clusterGateDiscoverManifests = orig })
	clusterGateDiscoverManifests = func(root string) []plugin.DiscoveredPlugin {
		return []plugin.DiscoveredPlugin{
			// Embedded local (rank 2).
			daemonManifest("weft-local", plugin.SourceEmbedded,
				"daemon:worker-lifecycle", "daemon:scheduler-frontier"),
			// Installed cloud plugin (rank 3) — higher precedence, must win.
			daemonManifest("cloud-daemon", plugin.SourceInstalled,
				"daemon:worker-lifecycle", "daemon:worker-fleet", "daemon:worker-operator"),
		}
	}

	set := resolveDaemonClusterCapabilities("/x", nil)
	for _, want := range []string{"daemon:worker-lifecycle", "daemon:worker-fleet", "daemon:worker-operator"} {
		if !set[want] {
			t.Fatalf("cloud provider must advertise %s, got %v", want, sortedCapabilityNames(set))
		}
	}
	// The cloud provider does not declare scheduler-frontier; the local
	// provider's caps must NOT bleed through (single-provider selection).
	if set["daemon:scheduler-frontier"] {
		t.Fatalf("only the winning cloud provider's caps must appear; local scheduler-frontier bled through: %v", sortedCapabilityNames(set))
	}
}

// TestClusterGate_WorkerRegisterAbsentInOSS is the real-tree AC check: applied
// to the actual rootCmd with an OSS (local-only) advertised set, the operator
// subcommands — including `weft worker register` — are hidden and rejected, and
// the `weft worker` parent is pruned; with a synthesized cloud set they become
// visible again. It mutates package-global commands, so it restores them via a
// final cloud-advertised pass and t.Cleanup.
func TestClusterGate_WorkerRegisterAbsentInOSS(t *testing.T) {
	execWorker := func(args ...string) error {
		rootCmd.SetArgs(args)
		return executeFixtureRoot(t)
	}
	origDiscover := clusterGateDiscoverManifests
	// Capture original visibility to restore after the test.
	origRegisterHidden := workerRegisterCmd.Hidden
	origWorkerHidden := workerCmd.Hidden
	t.Cleanup(func() {
		clusterGateDiscoverManifests = origDiscover
		// Restore visibility by re-gating with the operator capability advertised.
		cloud := map[string]bool{"daemon:worker-operator": true}
		applyClusterCapabilityGates(rootCmd, cloud)
		workerRegisterCmd.Hidden = origRegisterHidden
		workerCmd.Hidden = origWorkerHidden
	})

	// OSS: local advertises worker-lifecycle + scheduler-frontier, NOT operator.
	oss := map[string]bool{
		"daemon:worker-lifecycle":   true,
		"daemon:scheduler-frontier": true,
	}
	applyClusterCapabilityGates(rootCmd, oss)

	if !workerRegisterCmd.Hidden {
		t.Fatalf("OSS: `weft worker register` must be hidden from --help")
	}
	if err := execWorker("worker", "register", "--tenant", "t"); err == nil {
		t.Fatalf("OSS: `weft worker register` must error on direct invocation")
	} else if !strings.Contains(err.Error(), "does not advertise daemon:worker-operator") {
		t.Fatalf("OSS: register rejection must name the missing capability, got: %v", err)
	}
	// The `weft worker` parent is NOT pruned in OSS: the worker-lifecycle cluster
	// (e.g. `worker logs`) is advertised by the local backend, so the parent keeps
	// a visible child even though the operator subcommands are hidden.
	if workerCmd.Hidden {
		t.Fatalf("OSS: `weft worker` parent must stay visible (worker-lifecycle `logs` is advertised)")
	}
	if workerLogsCmd.Hidden {
		t.Fatalf("OSS: `weft worker logs` must be visible (daemon:worker-lifecycle advertised)")
	}
	// --help on the explicit gated command must NOT leak its usage; cobra
	// renders --help even for Hidden commands, so the help override must fire.
	var helpBuf bytes.Buffer
	workerRegisterCmd.SetErr(&helpBuf)
	workerRegisterCmd.SetOut(&helpBuf)
	if err := execWorker("worker", "register", "--help"); err != nil {
		t.Fatalf("OSS: `weft worker register --help` should not error, got: %v", err)
	}
	if strings.Contains(helpBuf.String(), "Usage:") {
		t.Fatalf("OSS: `weft worker register --help` leaked usage for a gated command:\n%s", helpBuf.String())
	}
	if !strings.Contains(helpBuf.String(), "does not advertise daemon:worker-operator") {
		t.Fatalf("OSS: gated --help must state unavailability, got:\n%s", helpBuf.String())
	}
	workerRegisterCmd.SetErr(nil)
	workerRegisterCmd.SetOut(nil)

	// Cloud: operator capability advertised -> register becomes visible+usable
	// (visibility only; we don't invoke its real remote path here).
	cloud := map[string]bool{"daemon:worker-operator": true}
	applyClusterCapabilityGates(rootCmd, cloud)
	if workerRegisterCmd.Hidden {
		t.Fatalf("cloud: `weft worker register` must be visible when worker-operator is advertised")
	}
	if workerCmd.Hidden {
		t.Fatalf("cloud: `weft worker` parent must be visible when it has a visible subcommand")
	}
}

func TestDaemonClusterCap_DisabledProviderYieldsEmpty(t *testing.T) {
	orig := clusterGateDiscoverManifests
	t.Cleanup(func() { clusterGateDiscoverManifests = orig })
	clusterGateDiscoverManifests = func(root string) []plugin.DiscoveredPlugin {
		return []plugin.DiscoveredPlugin{
			daemonManifest("weft-local", plugin.SourceEmbedded, "daemon:worker-lifecycle"),
		}
	}
	set := resolveDaemonClusterCapabilities("/x", map[string]struct{}{"weft-local": {}})
	if len(set) != 0 {
		t.Fatalf("disabled daemon provider must yield an empty capability set, got %v", sortedCapabilityNames(set))
	}
}

// fixtureConfigRoot writes contents to a fresh project's .weft/config.json with
// HOME isolated, so resolution observes only this file. It returns the project
// root.
func fixtureConfigRoot(t *testing.T, contents string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	state := filepath.Join(root, ".weft")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

// bindClusterGateProject points projectRoot() at root for the test and restores
// the previous binding on cleanup.
func bindClusterGateProject(t *testing.T, root string) {
	t.Helper()
	previous := activeProjectLocation
	activeProjectLocation = &projectLocation{root: root}
	t.Cleanup(func() { activeProjectLocation = previous })
}

// TestClusterCapabilities_MalformedConfigFailsClosed proves the fail-closed
// rule: an unresolvable plugin configuration publishes NO capabilities and logs
// a warning naming the error. A fail-open copy would publish the fixture
// winner's capability here.
func TestClusterCapabilities_MalformedConfigFailsClosed(t *testing.T) {
	root := fixtureConfigRoot(t, "not json")
	bindClusterGateProject(t, root)

	origDiscover := clusterGateDiscoverManifests
	t.Cleanup(func() { clusterGateDiscoverManifests = origDiscover })
	clusterGateDiscoverManifests = func(string) []plugin.DiscoveredPlugin {
		return []plugin.DiscoveredPlugin{
			daemonManifest("fixture-daemon", plugin.SourceEmbedded, "daemon:worker-lifecycle"),
		}
	}

	_, resolveErr := config.Resolve(root)
	if resolveErr == nil {
		t.Fatal("fixture: malformed config did not fail resolution")
	}

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	set := clusterCapabilities(root)
	if len(set) != 0 {
		t.Fatalf("unresolvable plugin config must publish no capabilities, got %v", sortedCapabilityNames(set))
	}
	if !strings.Contains(logs.String(), resolveErr.Error()) {
		t.Fatalf("warning must name the resolution error %q, got: %s", resolveErr.Error(), logs.String())
	}
}

// TestClusterCapabilities_DisabledProviderAbsent proves the authority's
// plugins_disabled set reaches the resolver: a provider the operator disabled
// contributes no capabilities.
func TestClusterCapabilities_DisabledProviderAbsent(t *testing.T) {
	root := fixtureConfigRoot(t, `{"plugins_disabled":["fixture-daemon"]}`)
	bindClusterGateProject(t, root)

	origDiscover := clusterGateDiscoverManifests
	t.Cleanup(func() { clusterGateDiscoverManifests = origDiscover })
	clusterGateDiscoverManifests = func(string) []plugin.DiscoveredPlugin {
		return []plugin.DiscoveredPlugin{
			daemonManifest("fixture-daemon", plugin.SourceEmbedded, "daemon:worker-lifecycle"),
		}
	}

	set := clusterCapabilities(root)
	if len(set) != 0 {
		t.Fatalf("disabled daemon provider must not publish capabilities, got %v", sortedCapabilityNames(set))
	}
}

// TestClusterCapabilities_ConsumersSurviveUnresolvableConfig proves every
// consumer tolerates the empty exposure: the roster and drain-list probes
// return false and the root gating hides/rejects a gated command, all without
// panic.
func TestClusterCapabilities_ConsumersSurviveUnresolvableConfig(t *testing.T) {
	root := fixtureConfigRoot(t, "not json")
	bindClusterGateProject(t, root)

	if workerFleetAdvertised() {
		t.Fatal("worker roster advertisement must be false when config cannot be resolved")
	}
	if processDrainListingAdvertised() {
		t.Fatal("process-drain advertisement must be false when config cannot be resolved")
	}

	saved := capabilityGatedCommands
	t.Cleanup(func() { capabilityGatedCommands = saved })
	capabilityGatedCommands = nil

	localRoot := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	var runs int
	child := newCounterCmd("register", &runs)
	localRoot.AddCommand(child)
	RegisterCapabilityGatedCommand(child, "daemon:worker-operator")

	applyClusterCapabilityGates(localRoot, clusterCapabilities(root))
	if !child.Hidden {
		t.Fatal("gated command must be hidden under an empty exposure")
	}
	if err := execThroughCobra(localRoot, "register"); err == nil {
		t.Fatal("gated command must be rejected under an empty exposure")
	}
	if runs != 0 {
		t.Fatalf("gated command must not run under an empty exposure; runs=%d", runs)
	}
}
