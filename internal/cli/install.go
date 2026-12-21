package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/plugin/assets"
	"wefthq.dev/weft/internal/storepaths"
)

func init() {
	// Parse errors occur before RunE; keep the asset-check invocation exit contract.
	installCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		if installAssetCheckRequested(os.Args[1:]) {
			return assetCheckFailure(err)
		}
		return err
	})
	installCmd.Flags().String("client", "", fmt.Sprintf("target client (one of: %s)", strings.Join(install.SupportedClients, ", ")))
	installCmd.Flags().Bool("all", false, "install into every detected client (config file exists OR binary on PATH)")
	installCmd.Flags().String("scope", "user", "config scope: 'user' or 'project'")
	installCmd.Flags().String("install-db", "", "Project store path to pass as --db when the MCP server starts in a project (default: select from the project)")
	installCmd.Flags().Bool("dry-run", false, "print the rendered config without writing it")
	installCmd.Flags().Bool("check-assets", false, "check Claude Code managed assets; read-only for client directories/index; may materialize ~/.weft/cache; exits 0 match, 1 changes, 2 error, 3 no/empty index")
	installCmd.Flags().Bool("force", false, "overwrite managed assets whose on-disk content was edited (drift); the prior on-disk hash is logged at INFO for audit")
	installCmd.Flags().Bool("accept-namespace", false, "downgrade aggregation conflict_policy=error to namespace for this run, allowing colliding install_as values to coexist by renaming both sides; the underlying manifest is NOT modified")

	uninstallCmd.Flags().String("client", "", fmt.Sprintf("target client (one of: %s)", strings.Join(install.SupportedClients, ", ")))
	uninstallCmd.Flags().Bool("all", false, "uninstall from every detected client")
	uninstallCmd.Flags().String("scope", "user", "config scope: 'user' or 'project'")
	uninstallCmd.Flags().Bool("dry-run", false, "print the rendered config without writing it")

	rootCmd.AddCommand(installCmd)
	rootCmd.AddCommand(uninstallCmd)
}

// installCmd registers the running weft binary as an MCP server in the
// target client's configuration. It is idempotent: re-running updates the
// binary path / db / scope without creating duplicates.
var installCmd = &cobra.Command{
	Use:   "install",
	Short: "Register weft with AI coding assistants and sync managed assets",
	Long: `Register the running weft binary as an MCP server in one or more AI
coding-assistant configurations. Idempotent: re-running on an already-installed
client updates the binary path / db / scope without creating duplicates.

This command also syncs managed skills + slash commands from active plugins into
the client's asset directory. By default the install refuses to overwrite a managed
file whose on-disk content was edited (drift), and rejects install_as collisions
declared with conflict_policy=error.

  --force            Overwrite drifted managed files. The prior on-disk hash is
                     logged at INFO so the operator has an audit trail of what
                     was clobbered. Does NOT clobber files weft never claimed.
  --accept-namespace Downgrade conflict_policy=error to namespace for THIS run.
                     Lets two plugins coexist by renaming both colliding sides
                     to <plugin>-<id>. The on-disk manifests are not modified.

Examples:
  weft install --client claude-code
  weft install --client cursor --scope project
  weft install --client gemini --scope project         # asset sync only
  weft install --client opencode --scope project       # asset sync only
  weft install --client pi --scope user                # asset sync only
  weft install --all --dry-run
  weft install --client codex --install-db /custom/path/sdlc.db
  weft install --client claude-code --force            # overwrite drifted assets
  weft install --all --accept-namespace                 # try a new plugin set`,
	RunE: func(cmd *cobra.Command, args []string) error {
		check, _ := cmd.Flags().GetBool("check-assets")
		if check {
			return runInstallAssetCheck(cmd, args)
		}
		force, _ := cmd.Flags().GetBool("force")
		acceptNS, _ := cmd.Flags().GetBool("accept-namespace")
		return runInstall(cmd, args, runInstallParams{
			remove:          false,
			force:           force,
			acceptNamespace: acceptNS,
		})
	},
}

// uninstallCmd removes the weft entry from one or more client configurations.
// It only removes the "weft" entry; all other mcpServers entries are preserved.
var uninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Remove weft MCP entries and managed assets",
	Long: `Remove the weft MCP server entry from one or more AI coding-assistant
configurations. Only the "weft" entry is removed; all other mcpServers entries
are preserved.

Examples:
  weft uninstall --client claude-code
  weft uninstall --all`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runInstall(cmd, args, runInstallParams{remove: true})
	},
}

// runInstallParams collects the small differences between install and
// uninstall. Keeping a single implementation prevents the two commands from
// drifting on flag handling, scope resolution, or output formatting.
type runInstallParams struct {
	remove bool
	// skipAssets disables the managed-asset sync. Used by
	// targeted unit tests that only care about the MCP-entry
	// behavior; production install always runs the full lifecycle.
	skipAssets bool
	// force, when true, threads down to AssetContext.Force so adapter
	// drift checks overwrite divergent files instead of refusing them.
	// Test seam: lets unit tests flip the flag without going through
	// cobra. Production callers route the --force CLI flag here.
	force bool
	// acceptNamespace, when true, downgrades any plugin.BundleSkill
	// conflict_policy="error" to "namespace" before aggregation. The
	// downgrade is per-run and operates on a deep copy of the bundles;
	// on-disk manifests are unchanged. Test seam: same as force.
	acceptNamespace bool
}

// installOutput abstracts stdout for tests. Production uses os.Stdout.
var installOutput io.Writer = os.Stdout

// installLookPath is exec.LookPath, indirected for tests so we can simulate
// "binary not on PATH" without touching the real PATH.
var installLookPath = exec.LookPath

// runInstall is the shared driver for install and uninstall. It resolves
// flags, picks installer adapters, and runs the read→mutate→render→write
// lifecycle for each one.
func runInstall(cmd *cobra.Command, _ []string, p runInstallParams) error {
	clientFlag, _ := cmd.Flags().GetString("client")
	all, _ := cmd.Flags().GetBool("all")
	scopeStr, _ := cmd.Flags().GetString("scope")
	dryRun, _ := cmd.Flags().GetBool("dry-run")

	if clientFlag == "" && !all {
		return fmt.Errorf("must specify --client <name> or --all")
	}
	if clientFlag != "" && all {
		return fmt.Errorf("--client and --all are mutually exclusive")
	}
	scope, err := parseScope(scopeStr)
	if err != nil {
		return err
	}

	// Pick installers.
	var installers []install.ClientInstaller
	if all {
		// Filter to clients that look "installed": their config file exists
		// OR their binary is on PATH. Otherwise we'd write into config dirs
		// for tools the user doesn't have.
		for _, ins := range install.All() {
			if !clientLooksInstalled(ins, scope) {
				continue
			}
			installers = append(installers, ins)
		}
		if len(installers) == 0 {
			return fmt.Errorf("--all: no clients detected (no config file present and no binary on PATH)")
		}
	} else {
		ins, err := install.New(clientFlag)
		if err != nil {
			return err
		}
		installers = []install.ClientInstaller{ins}
	}

	// For install (not uninstall) we need to know the weft binary path and
	// any explicit store argument.
	var serverEntry install.MCPServer
	if !p.remove {
		dbFlag, _ := cmd.Flags().GetString("install-db")
		serverEntry, err = buildServerEntry(dbFlag)
		if err != nil {
			return err
		}
	}

	root := projectRoot()

	// Aggregate the active plugin set's bundle assets into a single
	// MergedAssets snapshot. We do this once, ahead of the per-installer
	// loop, so every adapter sees the same set. Aggregation is pure
	// (no I/O against client config dirs) so it's safe even when
	// --dry-run is set.
	//
	// --accept-namespace is consumed at this boundary — we deep copy the
	// active bundles and rewrite ConflictPolicy="error" to "namespace" on
	// each skill before invoking the aggregator. Slash command policies are
	// left alone because slash command collisions have no namespace
	// alternative.
	var (
		merged         *assets.MergedAssets
		readSourceFile func(string, string) ([]byte, error)
	)
	if !p.skipAssets {
		merged, readSourceFile, err = aggregateInstallAssetsWithOptions(root, p.acceptNamespace)
		if err != nil {
			return fmt.Errorf("aggregate plugin assets: %w", err)
		}
	}

	var firstErr error
	var written []string // repository files this run wrote, for the .gitignore hint
	for _, ins := range installers {
		// MCP-entry path applies only to clients that implement the
		// MCPRegistrationInstaller capability (claude-code, codex, cursor).
		// Asset-only clients (gemini, opencode, pi) are dispatched by type
		// assertion rather than by sniffing a faked unsupported error: they
		// skip straight to the managed-asset sync below.
		mcp, mcpCapable := ins.(install.MCPRegistrationInstaller)
		if !mcpCapable {
			_, _ = fmt.Fprintf(installOutput, "skipped %s: no MCP config surface; syncing managed assets only\n", ins.Name())
			if !p.skipAssets {
				if assetErr := syncManagedAssets(ins, scope, root, merged, readSourceFile, p.remove, dryRun, p.force); assetErr != nil && firstErr == nil {
					firstErr = assetErr
				}
				written = append(written, managedAssetPaths(ins, scope, root)...)
			}
			continue
		}

		path, err := mcp.Detect(scope, root)
		if err != nil {
			if errors.Is(err, install.ErrUnsupportedScope) {
				_, _ = fmt.Fprintf(installOutput, "skipped %s: scope %q not supported for MCP entry\n", ins.Name(), scope)
				// The adapter may still support managed assets at this
				// scope (e.g. codex has no project MCP config but it
				// does have a project AGENTS.md). Try the asset path
				// anyway so an operator running --scope project gets
				// the full asset sync surface.
				if !p.skipAssets {
					if assetErr := syncManagedAssets(ins, scope, root, merged, readSourceFile, p.remove, dryRun, p.force); assetErr != nil && firstErr == nil {
						firstErr = assetErr
					}
					written = append(written, managedAssetPaths(ins, scope, root)...)
				}
				continue
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", ins.Name(), err)
			}
			_, _ = fmt.Fprintf(installOutput, "error %s: %v\n", ins.Name(), err)
			continue
		}

		cfg, err := mcp.Read(path)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", ins.Name(), err)
			}
			_, _ = fmt.Fprintf(installOutput, "error %s: %v\n", ins.Name(), err)
			continue
		}
		entry := serverEntry
		if p.remove {
			cfg, err = mcp.Remove(cfg, install.ServerName)
		} else {
			previous := install.ServerEntry(cfg, install.ServerName)
			entry.Env = previous.Env
			oldDB := entry.Env["WEFT_DB"]
			delete(entry.Env, "WEFT_DB")
			if isLegacyHomeStore(oldDB) {
				_, _ = fmt.Fprintf(installOutput, "%s (%s) %s: %s\n", ins.Name(), scope, displayHomePath(path), legacyMCPStoreGuidance)
			} else if len(entry.Args) == 1 && oldDB != "" {
				entry, err = buildServerEntry(oldDB)
				entry.Env = previous.Env
			} else if len(entry.Args) == 1 && len(previous.Args) == 3 && previous.Args[0] == "--db" && previous.Args[2] == "mcp" {
				entry.Args = previous.Args
			}
			if err == nil {
				cfg, err = mcp.Upsert(cfg, install.ServerName, entry)
			}
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", ins.Name(), err)
			}
			_, _ = fmt.Fprintf(installOutput, "error %s: %v\n", ins.Name(), err)
			continue
		}

		if dryRun {
			rendered, err := mcp.Render(cfg)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", ins.Name(), err)
				}
				continue
			}
			displayPath := displayHomePath(path)
			verb := "would install"
			if p.remove {
				verb = "would uninstall"
			}
			_, _ = fmt.Fprintf(installOutput, "%s weft → %s (%s) [dry-run]\n", verb, displayPath, scope)
			_, _ = fmt.Fprintln(installOutput, "---")
			_, _ = installOutput.Write(rendered)
			if !bytes.HasSuffix(rendered, []byte("\n")) {
				_, _ = fmt.Fprintln(installOutput)
			}
			_, _ = fmt.Fprintln(installOutput, "---")
			// Print asset sync diff alongside the MCP dry-run.
			if !p.skipAssets {
				if assetErr := syncManagedAssets(ins, scope, root, merged, readSourceFile, p.remove, true, p.force, entry); assetErr != nil && firstErr == nil {
					firstErr = assetErr
				}
			}
			continue
		}

		if err := mcp.Write(path, cfg); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", ins.Name(), err)
			}
			_, _ = fmt.Fprintf(installOutput, "error %s: %v\n", ins.Name(), err)
			continue
		}
		displayPath := displayHomePath(path)
		verb := "installed"
		if p.remove {
			verb = "uninstalled"
		}
		_, _ = fmt.Fprintf(installOutput, "%s weft → %s (%s)\n", verb, displayPath, scope)
		written = append(written, path)

		// Sync managed skills + slash commands after the MCP-entry write
		// succeeds. We do NOT roll back the MCP entry if asset sync fails
		// — the operator still has a working connection and can re-run
		// install to reconcile assets.
		if !p.skipAssets {
			if assetErr := syncManagedAssets(ins, scope, root, merged, readSourceFile, p.remove, false, p.force, entry); assetErr != nil && firstErr == nil {
				firstErr = assetErr
			}
			written = append(written, managedAssetPaths(ins, scope, root)...)
		}
	}
	if scope == install.ScopeProject && !p.remove && !dryRun {
		printGitignoreHint(installOutput, root, written)
	}
	return firstErr
}

// syncManagedAssets runs the plan→apply lifecycle for one installer.
// Adapters that don't implement AssetCapableInstaller are a silent no-op
// (today every installer in this package implements the interface; this
// guard is only for forward-compat).
//
// force, when true, sets AssetContext.Force so adapter drift checks
// allow overwrite of divergent on-disk content. Uninstall ignores
// force (the original uninstall drift policy is preserved).
func syncManagedAssets(
	ins install.ClientInstaller,
	scope install.Scope,
	root string,
	merged *assets.MergedAssets,
	readSourceFile func(string, string) ([]byte, error),
	remove, dryRun, force bool, server ...install.MCPServer,
) error {
	asAsset, ok := ins.(install.AssetCapableInstaller)
	if !ok {
		return nil
	}
	ctx := install.AssetContext{
		Scope:       scope,
		ProjectRoot: root,
		WeftVersion: effectiveVersion(),
		Merged:      merged,
		Force:       force && !remove,
	}
	if len(server) > 0 {
		ctx.Server = server[0]
	}
	return runAssetSyncForInstaller(installOutput, asAsset, ctx, readSourceFile, remove, dryRun)
}

// parseScope normalizes the --scope flag. We reject unknown values so users
// don't silently get user-scope when they meant something else.
func parseScope(s string) (install.Scope, error) {
	switch s {
	case "user":
		return install.ScopeUser, nil
	case "project":
		return install.ScopeProject, nil
	default:
		return "", fmt.Errorf("invalid --scope %q (must be 'user' or 'project')", s)
	}
}

const legacyMCPStoreGuidance = "This weft MCP entry sets WEFT_DB to the former HOME default. Reinstall this entry or remove WEFT_DB from the client's weft MCP environment, then restart the client. Start it in a weft project. The existing database is preserved. If you intentionally use that file, select it with --install-db from a project setup."

func isLegacyHomeStore(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	canonical := storepaths.ForProjectStore("", home).ProjectDB()
	return canonicalStoreSelection(path) == canonicalStoreSelection(canonical)
}

func canonicalStoreSelection(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(parent, filepath.Base(path))
	}
	return filepath.Clean(path)
}

// buildServerEntry constructs the command used to launch the MCP server.
func buildServerEntry(dbOverride string) (install.MCPServer, error) {
	binary, err := os.Executable()
	if err != nil {
		return install.MCPServer{}, fmt.Errorf("resolve weft binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(binary); err == nil {
		binary = resolved
	}

	args := []string{"mcp"}
	if dbOverride != "" {
		db, err := filepath.Abs(dbOverride)
		if err != nil {
			return install.MCPServer{}, fmt.Errorf("resolve project store: %w", err)
		}
		args = []string{"--db", db, "mcp"}
	}
	return install.MCPServer{Command: binary, Args: args}, nil
}

// clientLooksInstalled returns true when --all should target this client.
// Heuristic: the config file exists OR the client's binary is on PATH. We
// deliberately use OR so users who have only just installed a client (no
// config file yet) still get the entry written.
func clientLooksInstalled(ins install.ClientInstaller, scope install.Scope) bool {
	// MCP-capable clients can be detected via their config file path; asset-only
	// clients (no MCP surface) fall through to the binary-on-PATH check.
	if mcp, ok := ins.(install.MCPRegistrationInstaller); ok {
		if path, err := mcp.Detect(scope, projectRoot()); err == nil {
			if _, err := os.Stat(path); err == nil {
				return true
			}
		}
	}
	binary := clientBinary(ins.Name())
	if binary == "" {
		return false
	}
	if _, err := installLookPath(binary); err == nil {
		return true
	}
	return false
}

// clientBinary returns the conventional executable name for a client.
// Returned name is passed to exec.LookPath. Empty string means we don't
// know — caller treats as "not installed".
func clientBinary(name string) string {
	switch name {
	case "claude-code":
		return "claude"
	case "codex":
		return "codex"
	case "cursor":
		return "cursor"
	case "gemini":
		return "gemini"
	case "opencode":
		return "opencode"
	case "pi":
		return "pi"
	default:
		return ""
	}
}

// displayHomePath shortens an absolute path inside the user's home dir to
// `~/...` for friendly output. Used purely for display — the actual file
// operations always use the absolute path.
func displayHomePath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.Join("~", rel)
	}
	return path
}
