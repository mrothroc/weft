package cli

import (
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/assets"
)

type assetCheckError struct {
	code    int
	message string
}

func (e *assetCheckError) Error() string { return e.message }
func (e *assetCheckError) ExitCode() int { return e.code }
func assetCheckFailure(err error) error  { return &assetCheckError{2, err.Error()} }

// installAssetCheckRequested inspects raw arguments because flag parsing may
// fail before Cobra reaches --check-assets. Match boolean last-value semantics
// and stop at -- so positional arguments cannot select the check's exit contract.
func installAssetCheckRequested(args []string) bool {
	requested := false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--check-assets" {
			requested = true
		} else if value, ok := strings.CutPrefix(arg, "--check-assets="); ok {
			enabled, err := strconv.ParseBool(value)
			// An invalid check value is itself an asset-check invocation error.
			requested = err != nil || enabled
		}
	}
	return requested
}

func runInstallAssetCheck(cmd *cobra.Command, args []string) error {
	client, _ := cmd.Flags().GetString("client")
	if client != "claude-code" || len(args) != 0 {
		return assetCheckFailure(fmt.Errorf("--check-assets requires --client claude-code and no positional arguments"))
	}
	for _, flag := range []string{"all", "force", "dry-run", "install-db"} {
		if cmd.Flags().Changed(flag) {
			return assetCheckFailure(fmt.Errorf("--check-assets cannot be combined with --%s", flag))
		}
	}
	scopeText, _ := cmd.Flags().GetString("scope")
	scope, err := parseScope(scopeText)
	if err != nil {
		return assetCheckFailure(err)
	}
	accept, _ := cmd.Flags().GetBool("accept-namespace")
	root := projectRoot()
	binary, err := os.Executable()
	if err != nil {
		return assetCheckFailure(err)
	}
	// Attribution here is automatic VCS evidence, separate from development linker identity.
	revision := "unknown"
	revisionPresent := false
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				revision = s.Value
				revisionPresent = true
			}
		}
	}
	_, _ = fmt.Fprintf(installOutput, "client=%s scope=%s binary=%q version=%q revision=%q project=%q accept_namespace=%t\n", client, scope, binary, effectiveVersion(), revision, root, accept)
	_, _ = fmt.Fprintln(installOutput, "comparison=active plugin assets visible to this binary; repository/latest-release currency not checked")
	// Scope of this command, not a comparison outcome. Printed before discovery so
	// every path past flag validation carries it, including index absence.
	stamp := "absent"
	if revisionPresent {
		stamp = "present"
	}
	_, _ = fmt.Fprintf(installOutput, "reference=%s provenance=%s currency=%s reason=%s binary_stamp=%s\n", "binary-active-plugins", "this-process", "not_evaluated", "not_in_scope", stamp)
	var sources []string
	// This check is read-only with respect to client directories and their index.
	// Strict read-only discovery prevents a skipped invalid plugin from yielding a false match.
	bundles, reader, err := loadActivePluginBundles(root, assetDiscoveryOptions{strict: true, observe: func(dp plugin.DiscoveredPlugin) {
		sources = append(sources, fmt.Sprintf("source=%q origin=%q version=%q directory=%q", dp.Manifest.Name, dp.Source, dp.Manifest.Version, dp.Dir))
	}})
	if err != nil {
		return assetCheckFailure(err)
	}
	sort.Strings(sources)
	for _, s := range sources {
		_, _ = fmt.Fprintln(installOutput, s)
	}
	if accept {
		bundles = downgradeErrorPolicies(bundles)
	}
	merged, err := assets.Aggregate(bundles)
	if err != nil {
		return assetCheckFailure(err)
	}
	for _, warning := range merged.Warnings {
		_, _ = fmt.Fprintf(installOutput, "warning=%q\n", warning.Message)
	}
	report, err := install.InspectClaudeCodeAssets(install.AssetContext{Scope: scope, ProjectRoot: root, WeftVersion: effectiveVersion(), Merged: merged}, reader)
	if err != nil {
		return assetCheckFailure(err)
	}
	return printAssetStatus(installOutput, report)
}

func printAssetStatus(w io.Writer, r *install.AssetStatus) error {
	// Index is never nil here; see install.AssetStatus.Index for the guarantee
	// and the test that pins it. No nil check because no path reaches a nil Index.
	_, _ = fmt.Fprintf(w, "index_version=%q managed=%d\n", r.Index.WeftVersion, len(r.Index.Entries))
	counts := make(map[string]int)
	for _, f := range r.Findings {
		counts[f.Kind]++
		_, _ = fmt.Fprintf(w, "%s path=%q source=%q reason=%q\n", f.Kind, f.Path, f.Source, f.Reason)
	}
	_, _ = fmt.Fprintf(w, "result=%s stale=%d missing=%d new=%d obsolete=%d drift=%d conflict=%d unmanaged=%d skipped=%d\n", r.State, counts["STALE"], counts["MISSING"], counts["NEW"], counts["OBSOLETE"], counts["DRIFT"], counts["CONFLICT"], counts["UNMANAGED"], counts["SKIPPED"])
	switch r.State {
	case install.AssetStateInSync:
		_, _ = fmt.Fprintln(w, "managed assets match this binary's active plugin sources")
		return nil
	case install.AssetStateIndexAbsent:
		return &assetCheckError{3, "no managed index; install explicitly to onboard this client"}
	case install.AssetStateEmptyIndex:
		return &assetCheckError{3, "managed index exists but has no entries"}
	case install.AssetStateChangesRequired:
		return &assetCheckError{1, "managed asset changes required; review findings before running install"}
	default:
		return &assetCheckError{2, "asset comparison incomplete"}
	}
}
