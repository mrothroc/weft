package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
)

func init() {
	rootCmd.AddCommand(initCmd)
	initCmd.AddCommand(addExecutorCmd)
}

var initCmd = &cobra.Command{
	Use:   "init",
	Short: "Initialize a weft project",
	Long: `Initialize a weft project in the current directory.

Creates a .weft/ directory with default configuration. If the directory
already exists, the command exits successfully with a message.

After initialization, detects available executor CLIs on PATH. In interactive
mode, prompts to enable each detected executor. In non-interactive mode
(MCP/LLM), reports detection results without auto-enabling.`,
	RunE: runInit,
}

var addExecutorCmd = newAddExecutorCommand()

func newAddExecutorCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add-executor [name]",
		Short: "Enable a detected executor in the daemon config",
		Long: `Enable an executor in .weft/daemon.yaml.

With no flags, <name> must be a supported adapter detected on PATH and is
written as an enabled_executors preset. To register an adapter whose binary has
a different name, pass --adapter and --binary; the executor is then written as
an explicit executors entry with name, adapter and binary_path.`,
		Args: cobra.ExactArgs(1),
		RunE: runAddExecutor,
	}
	cmd.Flags().String("adapter", "", "adapter to activate; requires --binary")
	cmd.Flags().String("binary", "", "absolute path to the executor binary; requires --adapter")
	return cmd
}

// stateGitignore is the .weft/.gitignore a new project receives. Everything
// under .weft is machine-local by default: the live SQLite stores and their
// WAL files, credentials, runtime state, and per-machine config. The two
// repository-level declarations the docs tell users to commit stay visible.
const stateGitignore = `# Written by weft init. Weft's databases, credentials and runtime state are
# machine-local and must not be committed. Re-include a file below to share it.
*
!.gitignore
!process.yaml
!doc-generators.yaml
`

// versionControlHint tells a new project what to commit. weft install (not
// init) writes .mcp.json and the managed client files, so the hint covers them.
// Those files must stay machine-local: install treats a managed path that is
// present on disk but absent from this machine's index as user-authored and
// refuses to update it (internal/install claudeCodePlanWrite).
const versionControlHint = `Wrote .weft/.gitignore: weft's databases, credentials and runtime state stay out of Git; commit .weft/.gitignore.
weft install writes .mcp.json and, under .claude/, skills, commands and .claude/.weft-managed-index.json for this machine;
do not commit them. A project-scope weft install prints the exact .gitignore lines for what it wrote; add them to your .gitignore,
and run weft install on each machine: a committed copy without this machine's index is treated as user-authored and never updated.
`

// defaultConfig is the initial config.json content for a new project.
//
// Deployment mode (basic/local/cloud) was retired, so `weft init` no longer
// writes a "mode" key. The generated file is an empty JSON object; per-key
// settings (process, plugins, review_roots, ...) are added later via
// `weft config set`. The struct is retained as the typed shape of the
// generated file so future default keys have a home.
type defaultConfig struct{}

// DetectedExecutor describes an executor CLI found (or not) on PATH.
// Exported so the add-executor subcommand (T2) can reuse detection logic.
type DetectedExecutor struct {
	Name     string `json:"name"`
	Adapter  string `json:"adapter"`
	Path     string `json:"path,omitempty"`
	Detected bool   `json:"detected"`
}

// hostExecutorName is the executor that is always enabled as the host and is
// therefore never probed, offered, or added.
const hostExecutorName = "claude"

// lookPathFunc is the function used to look up executables on PATH.
// It defaults to exec.LookPath but can be overridden in tests.
var lookPathFunc = exec.LookPath

// probeableExecutorCandidates maps a CLI on PATH to the adapter it activates.
// It is FILTERED through executor.IsRegisteredAdapter below, so an entry whose
// adapter has no factory can never be offered: otherwise `weft init` would
// advertise a CLI that the daemon silently drops with "adapter not registered".
//
// The host executor is deliberately absent: it is always assumed present and
// is not probed.
var probeableExecutorCandidates = []struct {
	Name    string
	Adapter string
}{
	{Name: "codex", Adapter: "codex"},
	{Name: "opencode", Adapter: "opencode"},
	{Name: "pi", Adapter: "pi"},
}

// executorCandidates is the derived offer list actually shown to users. The
// filter is the whole point: the offered set is a function of the adapter
// registry, not a second hand-written list that can drift from it.
var executorCandidates = func() []struct {
	Name    string
	Adapter string
} {
	out := make([]struct {
		Name    string
		Adapter string
	}, 0, len(probeableExecutorCandidates))
	for _, c := range probeableExecutorCandidates {
		if executor.IsRegisteredAdapter(c.Adapter) {
			out = append(out, c)
		}
	}
	return out
}()

// offeredExecutorNames returns the executor names `weft init` will offer.
func offeredExecutorNames() []string {
	names := make([]string, 0, len(executorCandidates))
	for _, c := range executorCandidates {
		names = append(names, c.Name)
	}
	return names
}

// DetectExecutors probes PATH for known executor CLIs (see executorCandidates).
// Claude is always assumed present as the host executor and is not probed.
func DetectExecutors() []DetectedExecutor {
	var results []DetectedExecutor
	for _, c := range executorCandidates {
		d := DetectedExecutor{Name: c.Name, Adapter: c.Adapter}
		if path, err := lookPathFunc(c.Name); err == nil {
			d.Path = path
			d.Detected = true
		}
		results = append(results, d)
	}
	return results
}

// isInteractive reports whether the input file is connected to a terminal.
// A non-terminal character device such as /dev/null is not interactive.
func isInteractive(input *os.File) bool {
	fd := input.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

// isInteractiveFunc is the function used to check terminal mode.
// It defaults to isInteractive but can be overridden in tests.
var isInteractiveFunc = isInteractive

// promptEnableExecutors interactively prompts the user for each detected
// executor and writes a daemon.yaml with accepted executors.
func promptEnableExecutors(detected []DetectedExecutor, in io.Reader, out io.Writer, weftDir string) error {
	reader := bufio.NewReader(in)
	var accepted []string

	for _, d := range detected {
		if !d.Detected {
			continue
		}
		fmt.Fprintf(out, "Found %s at %s. Enable as executor? [y/N] ", d.Name, d.Path)
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("reading input: %w", err)
		}
		answer := strings.TrimSpace(strings.ToLower(line))
		if answer == "y" || answer == "yes" {
			if _, ok := daemon.ExecutorPreset(d.Name); ok {
				accepted = append(accepted, d.Name)
			}
		}
	}

	if len(accepted) == 0 {
		return nil
	}

	path := filepath.Join(weftDir, "daemon.yaml")
	added, err := daemon.EnableExecutors(path, accepted)
	if err != nil {
		return err
	}
	for _, a := range added {
		fmt.Fprintf(out, "Enabled executor: %s (adapter: %s)\n", a.Name, a.Adapter)
		if hint := nativeSessionModelHint(a.Name, a.Adapter); hint != "" {
			_, _ = fmt.Fprintf(out, "%s\n", hint)
		}
	}

	return nil
}

// nativeSessionModelHint tells the operator, where an executor is offered or
// enabled, that its adapter runs workflow stages in a native session. Its preset
// carries no model, so without one the first dispatch refuses with
// STAGE_MODEL_REQUIRED. It returns "" for adapters without that requirement.
func nativeSessionModelHint(name, adapter string) string {
	if !coreexecutor.NativeSessionAdapter(adapter) {
		return ""
	}
	return "Executor " + name + " runs workflow stages in a native session and needs a model: pass --model on the dispatch, set the stage's execution.model, or define it under executors: in .weft/daemon.yaml with model: <available-model-id>; otherwise dispatch refuses with " + coreexecutor.StageModelRequired + ". See weft docs get --topic multi-executor"
}

// executorDetectionReport is the JSON structure emitted in non-interactive mode.
type executorDetectionReport struct {
	Executors []DetectedExecutor `json:"executors"`
	Hint      string             `json:"hint"`
}

// reportDetectedExecutors writes detection results as structured JSON output
// for non-interactive consumers (MCP/LLM). Does not enable any executors.
func reportDetectedExecutors(detected []DetectedExecutor, out io.Writer) error {
	var names, commands, modelHints []string
	for _, d := range detected {
		if d.Detected {
			names = append(names, d.Name)
			commands = append(commands, "weft init add-executor "+d.Name)
			if h := nativeSessionModelHint(d.Name, d.Adapter); h != "" {
				modelHints = append(modelHints, h)
			}
		}
	}
	const dispatchOnly = " Executors are only needed to dispatch work to an engine (weft tasks dispatch); the first task needs none."
	const guideHint = " " + hostExecutorName + " is the default executor and is always enabled, so detection does not list it; it still needs an installed, logged-in " + hostExecutorName + " CLI. For the full guide: weft docs get --topic multi-executor"
	hint := "No executors detected on PATH." + dispatchOnly + guideHint
	if len(names) > 0 {
		hint = fmt.Sprintf("Detected executors: %s.%s To enable them for dispatch, ask the user and run: %s.",
			strings.Join(names, ", "), dispatchOnly, strings.Join(commands, "; ")) + guideHint
		for _, h := range modelHints {
			hint += " " + h
		}
	}
	report := executorDetectionReport{
		Executors: detected,
		Hint:      hint,
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling detection report: %w", err)
	}
	fmt.Fprintf(out, "\nExecutor detection results:\n%s\n", string(data))
	return nil
}

// writeInitFile creates an init artifact, reporting whether this call created
// it. An artifact that is already present is left untouched and reported as not
// created, as is one whose write failed.
func writeInitFile(state *os.Root, name string, data []byte) (bool, error) {
	f, err := state.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, writeErr := f.Write(data)
	err = errors.Join(writeErr, f.Close())
	return err == nil, err
}

// formatInitEntries renders a human-readable list of layout entries:
// "a, b and c".
func formatInitEntries(entries []string) string {
	switch len(entries) {
	case 0:
		return "nothing"
	case 1:
		return entries[0]
	default:
		return strings.Join(entries[:len(entries)-1], ", ") + " and " + entries[len(entries)-1]
	}
}

func runInit(cmd *cobra.Command, args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting current directory: %w", err)
	}

	weftDir := filepath.Join(cwd, ".weft")
	info, err := os.Lstat(weftDir)
	alreadyPresent := err == nil
	if alreadyPresent && !info.IsDir() {
		return fmt.Errorf("project state must be a physical directory: %s", weftDir)
	}
	if err := os.MkdirAll(weftDir, 0755); err != nil {
		return fmt.Errorf("creating .weft directory: %w", err)
	}
	state, err := os.OpenRoot(weftDir)
	if err != nil {
		return err
	}
	defer func() { _ = state.Close() }()
	if regularProjectEntry(weftDir, projectMarker) && regularProjectEntry(weftDir, "config.json") {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Already initialized")
		return nil
	}

	// missing and created record the layout entries this run adds, so a
	// partial .weft is reported as completed rather than untouched. They are
	// separate because a disabled workflow can be missing without being
	// created.
	var missing, created []string

	// Create .weft/workflows/ directory.
	workflowsDir := filepath.Join(weftDir, "workflows")
	workflowsExisted := false
	if info, err := os.Stat(workflowsDir); err == nil && info.IsDir() {
		workflowsExisted = true
	}
	if !workflowsExisted {
		missing = append(missing, "workflows/")
	}
	if err := os.MkdirAll(workflowsDir, 0755); err != nil {
		return fmt.Errorf("creating workflows directory: %w", err)
	}
	if !workflowsExisted {
		created = append(created, "workflows/")
	}

	// Create .weft/config.json with defaults.
	cfg := defaultConfig{}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}
	data = append(data, '\n')

	if !regularProjectEntry(weftDir, "config.json") {
		missing = append(missing, "config.json")
	}
	configPath := filepath.Join(weftDir, "config.json")
	wrote, err := writeInitFile(state, filepath.Base(configPath), data)
	if err != nil {
		return fmt.Errorf("writing config.json: %w", err)
	}
	if wrote {
		created = append(created, "config.json")
	}

	// Extract the default workflow YAML if it doesn't already exist.
	// When weft-local is in plugins_disabled, the bundled
	// software-engineering workflow is no longer available — skip extraction
	// rather than write a workflow the user explicitly disabled. Users in
	// that posture supply their own workflow plugin or .weft/workflows/default.yaml.
	workflowPath := filepath.Join(workflowsDir, "default.yaml")
	if _, err := os.Stat(workflowPath); os.IsNotExist(err) {
		missing = append(missing, "workflows/default.yaml")
		disabledSet, resolveErr := plugin.ResolveDisabledSet(cwd, nil)
		if resolveErr != nil {
			return resolveErr
		}
		defaultWorkflow, err := defaultWorkflowYAML(cwd, disabledSet)
		if err == nil {
			wroteWorkflow, writeErr := writeInitFile(state, filepath.Join("workflows", "default.yaml"), defaultWorkflowFile(defaultWorkflow))
			if writeErr != nil {
				return fmt.Errorf("writing default workflow: %w", writeErr)
			}
			if wroteWorkflow {
				created = append(created, "workflows/default.yaml")
			}
		} else if !errors.Is(err, errDefaultWorkflowDisabled) {
			return fmt.Errorf("loading default workflow: %w", err)
		}
	}

	// Keep live databases, credentials and runtime state out of Git. An
	// existing .weft/.gitignore is the project's and is never rewritten.
	wroteIgnore, err := writeInitFile(state, ".gitignore", []byte(stateGitignore))
	if err != nil {
		return fmt.Errorf("writing .weft/.gitignore: %w", err)
	}

	markerExisted := regularProjectEntry(weftDir, projectMarker)
	if !markerExisted {
		missing = append(missing, projectMarker)
	}
	if err := storepaths.PublishProjectMarker(state); err != nil {
		return err
	}
	if !markerExisted {
		created = append(created, projectMarker)
	}

	if alreadyPresent {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Completed the weft project in %s: .weft existed without %s; created %s.\n",
			cwd, formatInitEntries(missing), formatInitEntries(created))
	} else {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Initialized weft project in %s\n", cwd)
	}
	if wroteIgnore {
		_, _ = fmt.Fprint(cmd.OutOrStdout(), versionControlHint)
	}

	// Detect available executor CLIs on PATH.
	detected := DetectExecutors()

	if isInteractiveFunc(os.Stdin) {
		if err := promptEnableExecutors(detected, os.Stdin, cmd.OutOrStdout(), weftDir); err != nil {
			return fmt.Errorf("executor setup: %w", err)
		}
	} else {
		if err := reportDetectedExecutors(detected, cmd.OutOrStdout()); err != nil {
			return fmt.Errorf("executor detection report: %w", err)
		}
	}

	return nil
}

func runAddExecutor(cmd *cobra.Command, args []string) error {
	name := strings.ToLower(strings.TrimSpace(args[0]))
	adapter, binary := addExecutorExplicitFlags(cmd)
	if adapter != "" || binary != "" {
		return addExplicitExecutor(cmd, name, adapter, binary)
	}
	// add-executor adds exactly what init offers: a probeable CLI whose adapter
	// the host registers. The host executor is registered but never offered,
	// because it is always enabled.
	offered := offeredExecutorNames()
	if !slices.Contains(offered, name) {
		if name == hostExecutorName {
			return fmt.Errorf("executor %s is the default host executor and is always enabled", name)
		}
		return fmt.Errorf("unknown executor %q (supported adapters: %s); to register an adapter installed under a different binary, use --adapter <adapter> --binary <absolute-path>", name, executor.SupportedAdaptersHint())
	}
	if _, ok := daemon.ExecutorPreset(name); !ok {
		return fmt.Errorf("executor %q has no preset for its registered adapter", name)
	}

	var found bool
	for _, ex := range DetectExecutors() {
		if ex.Name == name && ex.Detected {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("executor %s not found on PATH", name)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting current directory: %w", err)
	}

	weftDir := filepath.Join(cwd, ".weft")
	daemonPath := filepath.Join(weftDir, "daemon.yaml")

	added, err := daemon.EnableExecutors(daemonPath, []string{name})
	if err != nil {
		return err
	}
	if len(added) == 0 {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Executor %s is already configured\n", name)
		return nil
	}
	def := added[0]
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added executor %s (adapter: %s, max_concurrent: %d)\n", name, def.Adapter, def.MaxConcurrent)
	if hint := nativeSessionModelHint(name, def.Adapter); hint != "" {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", hint)
	}

	return nil
}

// addExecutorExplicitFlags reads the optional --adapter and --binary flags. A
// command with no flags registered (as some tests build) yields empty strings,
// preserving the preset path.
func addExecutorExplicitFlags(cmd *cobra.Command) (adapter, binary string) {
	flags := cmd.Flags()
	if flags.Lookup("adapter") != nil {
		v, _ := flags.GetString("adapter")
		adapter = strings.ToLower(strings.TrimSpace(v))
	}
	if flags.Lookup("binary") != nil {
		v, _ := flags.GetString("binary")
		binary = strings.TrimSpace(v)
	}
	return adapter, binary
}

// addExplicitExecutor registers an executor whose adapter is installed under a
// differently named binary. It is the path behind --adapter/--binary; it does
// not consult PATH detection because the operator names the binary explicitly.
func addExplicitExecutor(cmd *cobra.Command, name, adapter, binary string) error {
	if name == "" {
		return fmt.Errorf("an executor name is required")
	}
	if adapter == "" {
		return fmt.Errorf("--adapter is required with --binary")
	}
	if binary == "" {
		return fmt.Errorf("--binary is required with --adapter")
	}
	if !executor.IsRegisteredAdapter(adapter) {
		return fmt.Errorf("adapter %q is not supported (supported adapters: %s)", adapter, executor.SupportedAdaptersHint())
	}
	if err := validateExecutorBinary(binary); err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting current directory: %w", err)
	}
	daemonPath := filepath.Join(cwd, ".weft", "daemon.yaml")
	def := daemon.ExecutorDefinition{Name: name, Adapter: adapter, BinaryPath: binary, MaxConcurrent: 1}
	added, err := daemon.EnableExecutorDefinition(daemonPath, def)
	if err != nil {
		return err
	}
	if len(added) == 0 {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Executor %s is already defined explicitly\n", name)
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added executor %s (adapter: %s, binary_path: %s, max_concurrent: %d)\n", name, def.Adapter, def.BinaryPath, def.MaxConcurrent)
	if hint := nativeSessionModelHint(name, def.Adapter); hint != "" {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", hint)
	}
	return nil
}

// validateExecutorBinary mirrors the daemon config loader's binary_path
// preflight so a bad path is refused before any bytes are written.
func validateExecutorBinary(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("--binary %q must be an absolute path", path)
	}
	if filepath.Clean(path) != path {
		return fmt.Errorf("--binary %q must be a clean path", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("--binary %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("--binary %q must point to a regular file", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("--binary %q must be executable", path)
	}
	return nil
}

// errDefaultWorkflowDisabled signals that the caller has disabled the plugin
// owning software-engineering and should NOT write any fallback workflow.
// It is the sentinel callers compare against to decide between "abort init"
// and "skip workflow extraction silently".
var errDefaultWorkflowDisabled = errors.New("default workflow disabled by plugins_disabled")

func defaultWorkflowYAML(projectRoot string, disabled map[string]struct{}) ([]byte, error) {
	if _, ok := disabled["weft-local"]; ok {
		return nil, errDefaultWorkflowDisabled
	}
	provider, err := plugin.DiscoverBundledProcessProviderExcluding(projectRoot, disabled)
	if err != nil {
		return nil, err
	}
	if provider == nil {
		return nil, fmt.Errorf("no bundled process provider is available")
	}
	return provider.GetPattern(context.Background(), "software-engineering")
}
