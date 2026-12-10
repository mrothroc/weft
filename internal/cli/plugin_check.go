package cli

import (
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"sort"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/cli/plugincheck"
	"wefthq.dev/weft/internal/plugin"
)

type pluginCheckError struct {
	code    int
	message string
}

func (e *pluginCheckError) Error() string { return e.message }
func (e *pluginCheckError) ExitCode() int { return e.code }

// Plugin-check outcomes emitted only by this package. MATCH, DIVERGED, and
// UNVERIFIABLE are plugincheck.OutcomeMatch, OutcomeDiverged, and OutcomeUnverifiable.
const (
	PluginOutcomeAbsent        = "PLUGIN_ABSENT"
	PluginOutcomeNotApplicable = "NOT_APPLICABLE"
)

type pluginCheckEntry struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Binary string `json:"binary"`
	plugincheck.Assessment
	Remedy string `json:"remedy"`
}
type pluginCheckReport struct {
	Scope       string             `json:"assessment_scope"`
	HostBinary  string             `json:"host_binary"`
	HostModule  string             `json:"host_module"`
	HostVersion string             `json:"host_version"`
	Outcome     string             `json:"outcome"`
	ExitCode    int                `json:"exit_code"`
	Reason      string             `json:"reason"`
	Plugins     []pluginCheckEntry `json:"plugins"`
}

func pluginCheckCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "check [name]", Short: "Diagnose installed plugin build-version alignment (not compatibility)",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 1 {
				return &pluginCheckError{2, "expected at most one plugin name"}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			output, _ := cmd.Flags().GetString("output")
			if output != "text" && output != "json" {
				return &pluginCheckError{2, "--output must be text or json"}
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			r := inspectPluginBuilds(projectRoot(), name)
			return printPluginCheck(cmd.OutOrStdout(), r, output)
		}}
	cmd.Flags().String("output", "text", "Output format: text or json")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &pluginCheckError{2, err.Error()} })
	return cmd
}

func inspectPluginBuilds(root, name string) pluginCheckReport {
	host, _ := debug.ReadBuildInfo()
	r := pluginCheckReport{Scope: "discovery_selected_on_disk_snapshot", Plugins: []pluginCheckEntry{}}
	r.HostBinary, _ = os.Executable()
	if host != nil {
		r.HostModule = host.Main.Path
		r.HostVersion = host.Main.Version
	}
	disabled, err := plugin.ResolveDisabledSet(root, nil)
	if err != nil {
		r.Outcome = plugincheck.OutcomeUnverifiable
		r.ExitCode = 2
		r.Reason = "config_unreadable: " + err.Error()
		return r
	}
	// Strict discovery may materialize bundled cache files, but never activates
	// providers or installs client assets. Do not silently drop broken sources.
	discovered, err := plugin.DiscoverAllIncludingDisabled(root, true)
	if err != nil {
		r.Outcome = plugincheck.OutcomeUnverifiable
		r.ExitCode = 2
		r.Reason = "discovery_failed: " + err.Error()
		return r
	}
	for _, dp := range discovered {
		if dp.Manifest == nil || (name != "" && dp.Manifest.Name != name) {
			continue
		}
		_, isDisabled := disabled[dp.Manifest.Name]
		r.Plugins = append(r.Plugins, assessPluginBuild(host, dp, isDisabled))
	}
	sort.Slice(r.Plugins, func(i, j int) bool { return r.Plugins[i].Name < r.Plugins[j].Name })
	finishPluginCheck(&r)
	if name != "" && len(r.Plugins) == 0 {
		r.Outcome = PluginOutcomeAbsent
		r.Reason = "plugin_not_installed"
	}
	return r
}

func assessPluginBuild(host *debug.BuildInfo, dp plugin.DiscoveredPlugin, disabled bool) pluginCheckEntry {
	m := dp.Manifest
	e := pluginCheckEntry{Name: m.Name, Source: dp.Source, Assessment: plugincheck.Assessment{Outcome: PluginOutcomeNotApplicable, Rows: []plugincheck.Row{}}}
	switch {
	case disabled:
		e.Reason = "disabled_plugin"
	case len(m.EnabledComponents()) == 0:
		e.Reason = "asset_only"
	case dp.Source == plugin.SourceBundled:
		e.Reason = "bundled_distribution"
	case dp.Source == plugin.SourceEmbedded:
		e.Reason = "embedded_distribution"
	case m.Transport != "stdio":
		e.Assessment = plugincheck.Unknown("remote_transport")
	default:
		path, err := plugin.ResolveBinary(m.Binary, dp.Dir)
		if err != nil {
			e.Assessment = plugincheck.Unknown("binary_resolution_failed: " + err.Error())
			break
		}
		e.Binary = path
		info, err := buildinfo.ReadFile(path)
		if err != nil {
			e.Assessment = plugincheck.Unknown("plugin_build_info_missing: " + err.Error())
			break
		}
		e.Assessment = plugincheck.Compare(host, info)
	}
	e.Remedy = pluginBuildRemedy(e)
	return e
}

func pluginBuildRemedy(e pluginCheckEntry) string {
	project := ""
	if e.Source == plugin.SourceProject {
		project = " --project"
	}
	remedy := "Inspect build provenance; rebuild the plugin against the intended host contracts and reinstall with: weft plugin install <plugin-source-directory> --force" + project + ". Rebuilding the host alone does not update this plugin."
	for _, r := range e.Rows {
		if r.Direction == "plugin_version_higher" {
			remedy += " Update the host to the intended compatible build; for a source installation use make install from its intended checkout, or reinstall a plugin built for this host."
			break
		}
	}
	if e.Outcome == plugincheck.OutcomeMatch {
		return "Declared versions align; this does not certify wire compatibility or auth health."
	}
	if e.Outcome == PluginOutcomeNotApplicable {
		return "Outside independently installed runtime-artifact scope; no alignment claim."
	}
	return remedy + " This is a diagnostic clue, not proof of the command failure."
}

func finishPluginCheck(r *pluginCheckReport) {
	// Deliberately parallel to weft install --check-assets: 0 aligned, 1
	// differences, 2 incomplete/error, 3 absent/empty assessment scope.
	r.Outcome = PluginOutcomeNotApplicable
	r.ExitCode = 3
	for _, p := range r.Plugins {
		switch p.Outcome {
		case plugincheck.OutcomeUnverifiable:
			r.Outcome = plugincheck.OutcomeUnverifiable
			r.ExitCode = 2
		case plugincheck.OutcomeDiverged:
			if r.ExitCode != 2 {
				r.Outcome = plugincheck.OutcomeDiverged
				r.ExitCode = 1
			}
		case plugincheck.OutcomeMatch:
			if r.ExitCode == 3 {
				r.Outcome = plugincheck.OutcomeMatch
				r.ExitCode = 0
			}
		}
	}
}
func printPluginCheck(w io.Writer, r pluginCheckReport, output string) error {
	if output == "json" {
		if err := json.NewEncoder(w).Encode(r); err != nil {
			return &pluginCheckError{2, err.Error()}
		}
	} else {
		_, _ = fmt.Fprintf(w, "plugin build-version check: outcome=%s exit_code=%d scope=%s host=%q module=%s version=%s reason=%q\n", r.Outcome, r.ExitCode, r.Scope, r.HostBinary, r.HostModule, r.HostVersion, r.Reason)
		for _, p := range r.Plugins {
			_, _ = fmt.Fprintf(w, "plugin=%q source=%s binary=%q outcome=%s reason=%q\n", p.Name, p.Source, p.Binary, p.Outcome, p.Reason)
			for _, row := range p.Rows {
				_, _ = fmt.Fprintf(w, "  module=%s host=%s plugin=%s direction=%s reason=%s\n", row.Module, row.HostVersion, row.PluginVersion, row.Direction, row.Reason)
			}
			_, _ = fmt.Fprintln(w, p.Remedy)
		}
	}
	if r.ExitCode != 0 {
		return &pluginCheckError{r.ExitCode, "plugin build-version check: " + r.Outcome}
	}
	return nil
}
