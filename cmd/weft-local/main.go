package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"wefthq.dev/weft/internal/worker/runtimepath"

	coreplugin "wefthq.dev/weft/core/plugin"
	hostplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/hostlifetime"
	"wefthq.dev/weft/internal/plugin/initdiag"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// Version is set at build time via ldflags:
//
//	-ldflags "-X main.Version=1.2.3"
var Version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runWithHost(ctx, run, hostlifetime.DefaultGrace); err != nil {
		fmt.Fprintf(os.Stderr, "weft-local: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error { return runWithTrace(ctx, initdiag.NewTrace(os.Stderr, nil)) }

func runWithTrace(ctx context.Context, trace *initdiag.Trace) error {
	return newChildInvocation().runWithTrace(ctx, trace)
}

type childInvocation struct{ inputs runtimepath.ProcessInputs }

func newChildInvocation() childInvocation {
	return childInvocation{inputs: runtimepath.CaptureProcess()}
}
func (i childInvocation) runWithTrace(ctx context.Context, trace *initdiag.Trace) (serveErr error) {
	if mode := os.Getenv(hostplugin.AdhocIssuerInspectionEnv); mode != "" {
		if mode != hostplugin.AdhocIssuerInspectionVersion {
			return fmt.Errorf("unsupported issuer inspection mode")
		}
		dbPath, err := resolveDBPath()
		if err != nil {
			return err
		}
		output, release, err := protocolStdout(os.Stdout)
		if err != nil {
			return err
		}
		defer release()
		return pluginserver.ServeAdhocIssuerInspection(ctx, os.Getenv("WEFT_PROJECT_ROOT"), dbPath, Version, os.Stdin, output)
	}
	done := trace.Begin("main.configuration")
	dbPath, err := resolveDBPath()
	if err != nil {
		return fmt.Errorf("resolve db path: %w", err)
	}

	projectRoot := os.Getenv("WEFT_PROJECT_ROOT")
	exportEnabled := resolveExportEnabled()
	reviewRoots := resolveReviewRoots()

	done()
	done = trace.Begin("main.plugin")
	options := pluginOptions(projectRoot, reviewRoots, exportEnabled, resolveClaimAuthorshipEnforcement())
	options = append(options, weftlocal.WithInitTrace(trace), weftlocal.WithRuntimeInputs(i.inputs.Paths),
		weftlocal.WithListPageBudget(resolveListPageBudgetFrom(os.Getenv("WEFT_PLUGIN_CONFIG"), os.Stderr)))
	readPolicy, readPolicyErr := hostplugin.DecodeSelectedStoreReadPolicy(os.Getenv(hostplugin.StoreAbsentReadsEnvKey))
	if readPolicyErr != nil {
		options = append(options, weftlocal.WithStoreReadRefusal(readPolicyErr.Error()))
	} else if readPolicy.RefusalMessage != "" {
		options = append(options, weftlocal.WithStoreReadRefusal(readPolicy.RefusalMessage))
	}
	plugin, err := weftlocal.New(dbPath, options...)
	done()
	if err != nil {
		return fmt.Errorf("init plugin: %w", err)
	}
	defer func() {
		if !errors.Is(serveErr, pluginserver.ErrDrainUnconfirmed) {
			_ = plugin.Close()
		}
	}()

	done = trace.Begin("main.validation")
	validationErr := workflows.ValidateBundledWorkflows()
	done()
	if err := validationErr; err != nil {
		return fmt.Errorf("validate bundled workflows: %w", err)
	}

	registry := pluginserver.NewRegistry()
	components, err := pluginserver.RegisterStdioHandlers(registry, plugin, trace)
	if err != nil {
		return err
	}

	server := pluginserver.NewServer("weft-local", Version, components, registry)
	server.SetInitTrace(trace)
	output, release, err := protocolStdout(os.Stdout)
	if err != nil {
		return err
	}
	defer release()
	return server.Serve(ctx, os.Stdin, output)
}

// resolveDBPath resolves the SQLite database path in priority order:
//  1. WEFT_DB env var — operator-explicit override (matches host convention)
//  2. WEFT_PROJECT_ROOT env var — set by the host when spawning the plugin process
//  3. Fallback: ~/.weft/sdlc.db
//
// The default file is sdlc.db (the context-scoped weft-local SDLC store), kept
// in sync with the host's defaultDBPath (internal/cli/root.go). This fallback is
// live: the daemon spawns this plugin with only WEFT_PROJECT_ROOT set (no
// WEFT_DB), so the WEFT_PROJECT_ROOT branch below resolves the worker's store.
func resolveDBPath() (string, error) {
	if v := os.Getenv("WEFT_DB"); v != "" {
		return v, nil
	}
	if root := os.Getenv("WEFT_PROJECT_ROOT"); root != "" {
		return filepath.Join(root, ".weft", "sdlc.db"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get home dir: %w", err)
	}
	return filepath.Join(home, ".weft", "sdlc.db"), nil
}

// parsePluginConfig decodes the JSON-encoded ConfigSnapshot the host forwards
// in WEFT_PLUGIN_CONFIG. It is the single point of WEFT_PLUGIN_CONFIG parsing
// shared by the resolve* helpers below. On a JSON error it emits a
// caller-supplied warning (so each consumer can describe its own fallback) and
// returns ok=false; callers then apply their own default. The empty-raw case is
// intentionally left to callers because their defaults differ (export disabled
// vs. design enforcement enabled vs. no review roots).
func parsePluginConfig(raw string, warn io.Writer, parseFailWarning string) (coreplugin.ConfigSnapshot, bool) {
	var snapshot coreplugin.ConfigSnapshot
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		if warn != nil {
			_, _ = fmt.Fprintf(warn, "weft-local: invalid WEFT_PLUGIN_CONFIG (%s): %v\n", parseFailWarning, err)
		}
		return coreplugin.ConfigSnapshot{}, false
	}
	return snapshot, true
}

// resolveExportEnabled reads the export.enabled flag from WEFT_PLUGIN_CONFIG
// (the JSON-encoded ConfigSnapshot forwarded by the host). Returns false if
// the env var is absent, unparseable, or the key is missing.
func resolveExportEnabled() bool {
	return resolveExportEnabledFrom(os.Getenv("WEFT_PLUGIN_CONFIG"), os.Stderr)
}

func resolveExportEnabledFrom(raw string, warn io.Writer) bool {
	if raw == "" {
		return false
	}
	cfg, ok := parsePluginConfig(raw, warn, "export disabled")
	if !ok {
		return false
	}
	return cfg.String("export.enabled") == "true"
}

// pluginOptions assembles the plugin construction options. Extracted from run()
// so the ENTRY POINT'S WIRING can be asserted rather than assumed: ADR 0001's
// enforcement shipped INERT because the option was correct and nothing called
// it, and a resolver that returns true while the option never reaches New() is
// exactly that failure wearing a passing unit test.
func pluginOptions(projectRoot string, reviewRoots []string, exportEnabled, enforceClaimAuthorship bool) []weftlocal.Option {
	opts := []weftlocal.Option{
		weftlocal.WithProjectRoot(projectRoot),
		weftlocal.WithReviewRoots(reviewRoots),
		weftlocal.WithExportEnabled(exportEnabled),
	}
	// ADR 0001's cutover. Until this landed, WithClaimAuthorshipEnforcement had
	// ZERO production callers in either plugin, so the refusal the ADR exists to
	// produce was unreachable by any operator of either shipped binary — which is
	// not the same thing as "off by default": off-by-default implies a switch, and
	// there was none, only a source edit plus a rebuild.
	if enforceClaimAuthorship {
		opts = append(opts, weftlocal.WithClaimAuthorshipEnforcement())
	}
	return opts
}

// ClaimAuthorshipEnforcementKey is the plugin-contributed config key that turns
// ADR 0001 claim-time authorship enforcement from observe into refusal. It is
// declared in plugins/weft-local/plugin.yaml under `config_keys`, which is what
// makes `weft config set authorship.claim_enforcement true` legal and forwards
// the resolved value here in WEFT_PLUGIN_CONFIG.
//
// It is a CONSTANT rather than a literal so a manifest/reader typo fails a test
// instead of half-enabling the guarantee: a key spelled one way in the manifest
// and another way here would be settable by an operator, forwarded to nowhere,
// and silently inert — while the operator believed enforcement was on. The cloud
// plugin declares and reads the SAME name for the same reason; two names would
// let an operator enable it in one plugin and believe it enabled in both, which
// is the cross-plugin divergence ADR 0001 calls worthless.
const ClaimAuthorshipEnforcementKey = "authorship.claim_enforcement"

// resolveClaimAuthorshipEnforcement reads the ADR 0001 cutover switch from
// WEFT_PLUGIN_CONFIG. Returns false — observe mode — when the env var is absent,
// unparseable, or the key is unset.
//
// The plugin owns that default deliberately. The host FORWARDS a plugin config
// key only when an operator set it in some tier and OMITS it otherwise, so that
// a host-fabricated default can never be mistaken for an operator's choice.
func resolveClaimAuthorshipEnforcement() bool {
	return resolveClaimAuthorshipEnforcementFrom(os.Getenv("WEFT_PLUGIN_CONFIG"), os.Stderr)
}

func resolveClaimAuthorshipEnforcementFrom(raw string, warn io.Writer) bool {
	if raw == "" {
		return false
	}
	cfg, ok := parsePluginConfig(raw, warn, "claim authorship enforcement disabled")
	if !ok {
		return false
	}
	return cfg.String(ClaimAuthorshipEnforcementKey) == "true"
}

// resolveReviewRoots reads the additive `review_roots` allowlist from
// WEFT_PLUGIN_CONFIG (the JSON-encoded ConfigSnapshot forwarded by the host)
// so `code action=review` can honor a `root` parameter pointing at a
// feature-branch worktree outside WEFT_PROJECT_ROOT. Mirrors the
// `review_roots` config key consumed by plugins/weft-local/tools.
// Returns nil if the env var is absent,
// unparseable, or the key is missing — code review then stays confined to
// WEFT_PROJECT_ROOT.
func resolveReviewRoots() []string {
	return resolveReviewRootsFrom(os.Getenv("WEFT_PLUGIN_CONFIG"), os.Stderr)
}

func resolveReviewRootsFrom(raw string, warn io.Writer) []string {
	if raw == "" {
		return nil
	}
	snapshot, ok := parsePluginConfig(raw, warn, "review_roots ignored")
	if !ok {
		return nil
	}
	roots := snapshot.StringSlice("review_roots")
	if len(roots) == 0 {
		return nil
	}
	return roots
}

const listPageBudgetKey = "list.max_page_bytes"

func resolveListPageBudgetFrom(raw string, warn io.Writer) int {
	if raw == "" {
		return weftlocal.DefaultListPageBudget
	}
	snapshot, ok := parsePluginConfig(raw, warn, "using default list page budget")
	if !ok || !snapshot.Has(listPageBudgetKey) {
		return weftlocal.DefaultListPageBudget
	}
	value, err := strconv.ParseUint(snapshot.String(listPageBudgetKey), 10, 32)
	if err != nil || value < weftlocal.MinListPageBudget || value > weftlocal.MaxListPageBudget {
		if warn != nil {
			_, _ = fmt.Fprintf(warn, "weft-local: %s must be a decimal byte count from %d through %d. Using %d bytes\n",
				listPageBudgetKey, weftlocal.MinListPageBudget, weftlocal.MaxListPageBudget, weftlocal.DefaultListPageBudget)
		}
		return weftlocal.DefaultListPageBudget
	}
	return int(value)
}
