package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/redaction"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// cliApp is the shared application instance for CLI commands.
// It is initialized in PersistentPreRunE and closed in PersistentPostRunE.
// Commands that don't need a store (version, mcp, completion, plugin) skip
// initialization.
var cliApp *app.App

// skipAppInit lists top-level command names that should NOT initialize the App.
// These commands either create their own App (mcp) or don't need a store.
var skipAppInit = map[string]bool{
	"version":       true,
	"mcp":           true,
	"completion":    true,
	"plugin":        true,
	"help":          true,
	"auth":          true, // auth manages its own auth client
	"config":        true, // config reads/writes config files only
	"daemon":        true, // daemon manages its own App lifecycle
	"docs":          true, // docs reads embedded documentation only
	"init":          true, // init creates .weft/ directory, no store needed
	"install":       true, // install only writes external client config files
	"land":          true, // land opens its scoped providers after admitting the queue project
	"quest-migrate": true, // one-shot quest cutover operates on sqlite files directly, no plugin app
	"scheduler":     true, // scheduler manages its own App/daemon lifecycle (like daemon)
	"sync":          true, // sync builds its own plugin system (local→cloud)
	"uninstall":     true, // uninstall only removes external client config entries
	"workflow":      true, // workflow reads/writes YAML files only
	"worker":        true, // worker registration manages auth and remote registration directly
	"run":           true, // run inspection reads the host database directly
	"skill":         true, // skill list/generate read manifests and files; generate opts back into app boot

	"dispatch-recovery": true, // Only settle-refused lazily opens its own provider read route.
}

// requiresAppAnnotation lets one subcommand of a skipAppInit top-level command
// opt back into App boot, for a verb that reads through the App while its
// siblings manage their own lifecycle (e.g. `weft worker liveness`).
const requiresAppAnnotation = "weft:requires-app"

// appInitSkipped reports whether initApp leaves cliApp unset for cmd: its
// top-level command is in skipAppInit and cmd has not opted in.
func appInitSkipped(cmd *cobra.Command) bool {
	if usesOwnDaemonRoute(cmd) {
		return true
	}
	if cmd.Annotations[requiresAppAnnotation] == "true" {
		return false
	}
	return skipAppInit[commandName(topLevelCommand(rootCmd, cmd))]
}

// storageOptionalCommands lists top-level commands that DO build the App but do
// NOT use the SDLC storage provider, so App boot must not enforce the SDLC
// storage-readiness probe for them. Currently only the interactive `quest`
// command, which the host core serves from a separate .weft/quest.db
// (internal/app/app_quest_core.go), independent of the SDLC store.
//
// Membership here is what lets `weft quest` boot + serve even when the
// weft-local SDLC store is broken/unmigratable, and keeps a quest-only run from
// materializing sdlc.db (the readiness probe's ping is the boot step that would
// otherwise force the lazy SDLC store open). Every command NOT listed here
// requires a ready SDLC store — the fail-closed default. Do NOT add a command
// here unless it genuinely never touches the SDLC storage provider.
var storageOptionalCommands = map[string]bool{
	"gate":              true,
	questCatalogCommand: true,
}

// commandRequiresStorageReady reports whether the App booted for the given
// top-level command must enforce the SDLC storage-readiness probe. It is the
// value passed as requireStorageReady to app.NewWithContext. Defaults to true
// (fail closed) for any command not explicitly listed as storage-optional.
func commandRequiresStorageReady(cmdName string) bool {
	return !storageOptionalCommands[cmdName]
}

var rootCmd = &cobra.Command{
	Use:   "weft",
	Short: "Project management tool",
	Long: `weft — process automation and workflow management.

Manage work items, pipelines, and plugins from the command line.
Domain-specific tools (tasks, releases, designs, etc.) are provided by active plugins.
Run 'weft <command> --help' for details on any command.`,
	SilenceUsage:  true,
	SilenceErrors: true,
}

func init() {
	refreshRootVersion()
	rootCmd.PersistentFlags().String("db", "", "path to the local SQLite store for an initialized project (default: select from the project; quest.db resolves beside it; daemon.db stays under the project root)")
	rootCmd.PersistentFlags().BoolP("verbose", "v", false, "enable verbose logging")

	rootCmd.PersistentPreRunE = unboundInvocation
	rootCmd.PersistentPostRunE = closeApp

	rootCmd.AddCommand(versionCmd)
	rootCmd.AddCommand(mcpCmd)
	// --docs-only serves only the documentation tool with no App boot, store,
	// plugin subprocess, maintenance enrollment or filesystem write. It is on
	// the read-only enrollment allowlist; see internal/cli/readonly_commands.go.
	mcpCmd.Flags().Bool("docs-only", false, "serve only the documentation tool (no store, plugin boot, enrollment or writes)")
}

// initApp initializes the shared App instance for CLI commands that need
// a store. Commands in skipAppInit are excluded.

func initApp(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) error {
	return initializeApp(cmd, args, inputs)
}

// initializeApp owns App initialization so the host-only recorder observes the
// real entry. The Cobra adapter only forwards the invocation's captured inputs.
func initializeApp(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) (startupErr error) {
	if _, err := redaction.Environment(os.Environ()); err != nil {
		return err
	}
	if cmd == tasksDispatchCmd && foregroundPlacement(cmd) {
		return nil
	}
	if help, _ := cmd.Flags().GetBool("help"); help || commandOnlyDisplaysHelp(cmd) {
		return nil
	}
	if cmd == versionCmd {
		return nil
	}
	location := projectFor(inputs)
	if err := admitStandaloneCLIStore(cmd, location.root, dbPath()); err != nil {
		return err
	}
	if !skipsMaintenanceEnrollmentCommand(cmd) {
		if err := retainMaintenanceCommand(cmd, location.root, inputs.Paths); err != nil {
			return err
		}
		defer func() {
			if startupErr != nil {
				startupErr = errors.Join(startupErr, closeMaintenanceCommand(cmd))
			}
		}()
	}
	// Set log level: ERROR by default, WARN with -v, DEBUG with WEFT_LOG_LEVEL.
	verbose, _ := cmd.Flags().GetBool("verbose")
	configureLogging(verbose)

	if cliApp != nil {
		sel := liveBundleTools(cliApp)
		if err := pluginproxy.Register(rootCmd, sel); err != nil {
			slog.Warn("plugin proxy registration failed", "error", err)
		}
		return nil
	}

	if appInitSkipped(cmd) {
		return nil
	}

	root := location.root
	if err := requireProjectRoot(root); err != nil {
		return err
	}

	// Check if the resolved root actually contains a .weft/ directory.
	// If not, no project has been initialized — guide the user to run weft init.
	weftDir := filepath.Join(root, ".weft")
	if info, err := os.Stat(weftDir); err != nil || !info.IsDir() {
		return &NavigationalError{
			Err:        fmt.Errorf("no weft project found"),
			Suggestion: "weft init",
		}
	}

	resolved, err := config.Resolve(root)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	apiURL := getAPIURL()

	apiKey, _ := inputs.LookupEnv("WEFT_API_KEY")

	capReg := capability.New()
	registerCLICapabilities(capReg)

	coreRead := cmd == workerEscalationsCmd
	isRead := coreRead || cmd == reconcileCmd || isStorageReadVerb(cmd.Name())
	requireStorage := !coreRead && commandRequiresStorageReady(commandName(topLevelCommand(rootCmd, cmd)))
	if !coreRead && (!isRead || !requireStorage) {
		if err := location.prepareWrite(); err != nil {
			return err
		}
	}
	ctx := app.WithCanonicalStorePolicy(cmd.Context(), isRead)
	if coreRead {
		ctx = app.WithCoreReadBoot(ctx)
	}
	application, err := app.NewWithContext(ctx, dbPath(), root, resolved, nil, apiURL, apiKey, capReg, requireStorage, isRead, explicitDBSelection(), inputs)
	if err != nil {
		return &cliAppStartupError{cause: fmt.Errorf("initializing application: %w", err)}
	}
	cliApp = application
	sel := liveBundleTools(cliApp)
	if err := pluginproxy.Register(rootCmd, sel); err != nil {
		slog.Warn("plugin proxy registration failed", "error", err)
	}
	return nil
}

func configureLogging(verbose bool) {
	logLevel := slog.LevelError
	if verbose {
		logLevel = slog.LevelWarn
	}
	slog.SetDefault(newCLILogger(logLevel))
}

func newCLILogger(logLevel slog.Level) *slog.Logger {
	if envLevel := os.Getenv("WEFT_LOG_LEVEL"); envLevel != "" {
		_ = logLevel.UnmarshalText([]byte(envLevel))
	}
	return slog.New(plugin.NewSecretLogHandler(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel}), os.Environ()))
}

func liveBundleTools(application *app.App) []app.ActiveBundleTool {
	return application.ActiveBundleToolsWithDiagnostics(newCLILogger(slog.LevelWarn))
}

// closeApp shuts down the shared App, closing plugins and database connections.
func closeApp(cmd *cobra.Command, args []string) (closeErr error) {
	defer func() { closeErr = errors.Join(closeErr, closeMaintenanceCommand(cmd)) }()

	if cliApp != nil {
		err := cliApp.Close()
		cliApp = nil
		return err
	}
	return nil
}

// defaultDBPath derives a store path only from a selected project.
func defaultDBPath() string {
	return storepaths.ForProjectStore("", projectRoot()).ProjectDB()
}

func findProjectRoot(supplied ...runtimepath.ProcessInputs) string {
	if len(supplied) != 0 {
		return locateProject(supplied[0]).root
	}
	return boundProject().root
}

func projectRoot() string {
	if activeProjectLocation != nil {
		return activeProjectLocation.root
	}
	return findProjectRoot()
}

// dbPath returns the effective SDLC/project store path, respecting the WEFT_DB
// environment variable as an override, then falling back to the --db flag. This
// designates the local project store; quest resolves beside it. The daemon
// store remains rooted at <projectRoot>/.weft (internal/storepaths).
func dbPath() string {
	if envDB := os.Getenv("WEFT_DB"); envDB != "" {
		return envDB
	}
	p, _ := rootCmd.Flags().GetString("db")
	if p == "" {
		p, _ = rootCmd.PersistentFlags().GetString("db")
	}
	if p == "" {
		p = defaultDBPath()
	}
	return p
}

// getAPIURL returns the remote API URL resolved by the auth/session layer.
// Setting WEFT_API_URL="" explicitly disables the API (returns "").
func getAPIURL() string {
	return authconfig.AuthAPIURL(projectRoot())
}

func registerCLICapabilities(capReg *capability.Registry) {
	capReg.Register(capability.Capability{
		Name: "storage:local", Category: capability.Storage,
		Trust: capability.TrustLocal, Source: "core",
		Label: "Data stored in local SQLite database",
	})
}

func registerStartupPluginCommands(resolved commandResolution, selectedDB string, explicitDB bool, inputs runtimepath.ProcessInputs) error {
	if !shouldRegisterStartupPluginCommands(resolved) {
		return nil
	}

	location := projectFor(inputs)
	root := location.root
	if root == "" {
		blockedTools := location.rejectedTools()
		name := resolved.topName()
		if len(blockedTools) != 0 && name == "" {
			names := make([]string, 0, len(blockedTools))
			for _, blocked := range blockedTools {
				names = append(names, blocked.definition.Name)
			}
			name = resolveDeclaredCommand(rootCmd, resolved.remaining, names, false).topName()
		}
		for _, blocked := range blockedTools {
			if blocked.definition.Name == name {
				return projectNavigation(blocked.refusal)
			}
		}
		if name == "" && inputs.Paths.HomeErr != nil {
			// Match the refusal without registering a proxy under incomplete ownership.
			embedded, _ := plugin.DiscoverEmbedded()
			names := embeddedToolNames(embedded)
			if resolveDeclaredCommand(rootCmd, resolved.remaining, names, false).top != nil {
				return projectNavigation(location.storeRefusal(unresolvedHomeGuidance))
			}
		}
		return nil
	}
	if !hasLiveCatalogProject(root) {
		return nil
	}

	configSnapshot, err := config.Resolve(root)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	capReg := capability.New()
	registerCLICapabilities(capReg)

	// Resolve the same bootstrapped leaf Cobra will dispatch, including flags
	// before or after the command. Dynamic-only catalogs may not resolve yet.
	isReadVerb := resolved.err == nil && !resolved.lookupOnly && isStorageReadVerb(resolved.cmd.Name())

	if !isReadVerb {
		if err := location.prepareWrite(); err != nil {
			return err
		}
	}
	apiKey, _ := inputs.LookupEnv("WEFT_API_KEY")
	ctx := app.WithCanonicalStorePolicy(commandContext(), isReadVerb)
	application, err := app.NewWithContext(ctx, selectedDB, root, configSnapshot, nil, getAPIURL(), apiKey, capReg, commandRequiresStorageReady(resolved.topName()), isReadVerb, explicitDB, inputs)
	if err != nil {
		return fmt.Errorf("initializing application: %w", err)
	}
	cliApp = application

	sel := liveBundleTools(cliApp)
	pluginproxy.Reset(rootCmd)
	if err := pluginproxy.Register(rootCmd, sel); err != nil {
		return err
	}
	ensureDispatchCompatibilityCommand()
	return nil
}

// commandOnlyDisplaysHelp identifies usage-only commands without guessing from
// action names. Proxy parents are runnable, but their handler only prints help.
func commandOnlyDisplaysHelp(cmd *cobra.Command) bool {
	return !cmd.Runnable() || pluginproxy.IsHelpOnlyCommand(cmd) ||
		(cmd.Name() == "help" && cmd.Parent() == rootCmd)
}

// startupHelpRequested mirrors Cobra's help/usage dispatch before App boot.
// Parse disposable flag values so slices and other command state are not changed
// before Cobra parses the invocation itself. Using pflag also respects flag
// values, shorthand groups, explicit false, and the -- terminator.
func startupHelpRequested(resolved commandResolution) bool {
	cmd := resolved.cmd
	if resolved.err != nil || resolved.lookupOnly || cmd.DisableFlagParsing {
		return false
	}
	flags := startupFlags(cmd, "startup-help", startupUsageFlags(cmd))
	if commandOnlyDisplaysHelp(cmd) {
		if cmd.Name() == "help" && cmd.Parent() == rootCmd {
			return true
		}
		// A help-only parent can gain an action during live registration.
		// Tolerate the missing action's flags while looking for its operand
		// or a help request.
		flags.ParseErrorsAllowlist.UnknownFlags = true
		if err := flags.Parse(resolved.remaining); err != nil {
			return true
		}
		return startupBool(flags, "help") || flags.NArg() == 0 || flags.Arg(0) == "help"
	}
	return flags.Parse(resolved.remaining) == nil && startupBool(flags, "help")
}

// Only the root and the version command can use the static version path.
func startupVersionRequested(resolved commandResolution) bool {
	cmd := resolved.cmd
	if resolved.err != nil || cmd.DisableFlagParsing || (cmd != rootCmd && cmd != versionCmd) {
		return false
	}
	flags := startupFlags(cmd, "startup-version", startupUsageFlags(cmd))
	return flags.Parse(resolved.remaining) == nil && !startupBool(flags, "help") &&
		(cmd == versionCmd || startupBool(flags, "version"))
}

func rawArgsVerbose(args []string) bool {
	for _, arg := range args {
		switch {
		case arg == "-v" || arg == "--verbose":
			return true
		case strings.HasPrefix(arg, "--verbose="):
			return strings.TrimPrefix(arg, "--verbose=") == "true"
		}
	}
	return false
}

// explicitDBSelection is evaluated after Cobra parses flags. A nonempty env
// override is explicit even when no flag was passed; defaults are not.
func explicitDBSelection() bool {
	return os.Getenv("WEFT_DB") != "" || rootCmd.PersistentFlags().Changed("db")
}

func dbPathFromArgs(args []string) string {
	path, _ := dbSelectionFromArgs(args)
	return path
}

// dbSelectionFromArgs preserves early catalog boot's path precedence while
// carrying operator intent to the provider-aware guard before Cobra dispatch.
func dbSelectionFromArgs(args []string) (string, bool) {
	if envDB := os.Getenv("WEFT_DB"); envDB != "" {
		return envDB, true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return dbPath(), explicitDBSelection()
		case arg == "--db" && i+1 < len(args):
			return args[i+1], true
		case strings.HasPrefix(arg, "--db="):
			return strings.TrimPrefix(arg, "--db="), true
		}
	}
	return dbPath(), explicitDBSelection()
}

func shouldRegisterStartupPluginCommands(resolved commandResolution) bool {
	cmd := resolved.cmd
	if cmd == reconcileCmd || cmd == gateCmd || cmd == gateRunCmd || cmd == recoverBindingCmd || isWorkspaceRecoveryCommand(cmd) || cmd == workspaceListCmd || usesOwnDaemonRoute(cmd) {
		return false
	}
	if resolved.leadingUsage || startupHelpRequested(resolved) || resolved.unresolvedHelp || foregroundDispatchRequested(resolved) {
		return false
	}
	if resolved.top == nil {
		// A root lookup failure can name a tool added by live registration.
		return resolved.err != nil
	}
	// A bootstrapped proxy can already resolve with no live transport.
	return !skipAppInit[resolved.topName()]
}

// Execute runs the root command. It is the single entry point called by main.
//
// bootstrapEmbeddedProxyTools runs here, AFTER every package init() has had a
// chance to register static proxy subcommands but BEFORE cobra resolves the
// command path. The bootstrap builds plugin-proxy parents and action
// subcommands so plugin commands resolve to real dispatch closures even when
// the proxy's transport-wiring step (initApp's pluginproxy.Register call) has
// not run yet. The dispatch closure looks up the live transport at
// command-execute time from the proxy's tool registry, which initApp populates
// with the wired transport.
func Execute() { newInvocation().execute() }

func (i invocation) execute() {
	restore := i.bind(rootCmd)
	defer restore()
	exitScope := &commandExitScope{}
	previousExitScope := activeCommandExitScope.Swap(exitScope)
	defer func() {
		exitScope.finish()
		activeCommandExitScope.CompareAndSwap(exitScope, previousExitScope)
	}()
	argv := os.Args[1:]
	resolved := resolveInvocation(rootCmd, argv)
	if handled, err := workerCollectorInvocation(resolved, argv); handled {
		if err != nil {
			exitCommandError(err)
		}
		return
	}
	if isHeadlessStartupInvocation(resolved) {
		boot, err := consumeHeadlessStartup()
		if err != nil {
			exitCommandError(err)
		}
		activeHeadlessStartup = boot
		rootCmd.SetContext(boot.ctx)
	}

	if issuerContextInvocation(resolved) {
		executeIssuerContext(resolved.cmd)
		return
	}
	// Version consumes no project, runtime or plugin resources. Let Cobra render
	// and validate it before bootstrap can discover/materialize a plugin.
	if startupVersionRequested(resolved) {
		refreshRootVersion()
		if err := rootCmd.Execute(); err != nil {
			exitCommandError(err)
		}
		return
	}

	fleetAdmin := isFleetAdminCommand(resolved.cmd)
	if err := validateStartupRuntime(i.inputs.Paths); err != nil {
		if fleetAdmin {
			exitFleetError(rootCmd, errFleetStore)
		}
		exitCommandError(err)
	}
	selectedDB, explicitDB := dbSelectionFromArgs(argv)
	if resolved.err == nil && !resolved.lookupOnly && !startupHelpRequested(resolved) && !resolved.unresolvedHelp {
		if err := admitStandaloneCLIStore(resolved.cmd, projectRoot(), selectedDB); err != nil {
			exitCommandError(err)
			return
		}
	}
	if !startupHelpRequested(resolved) && !resolved.unresolvedHelp && !skipsMaintenanceEnrollment(resolved) {
		ctx, finish, err := maintenance.StartHost(rootCmd.Context(), projectRoot(), "cli-start", i.inputs.Paths)
		if err != nil {
			if fleetAdmin {
				exitFleetError(rootCmd, errFleetStore)
			}
			if homeErr := i.inputs.Paths.HomeErr; homeErr != nil && errors.Is(err, homeErr) && boundProject().guidance == unresolvedHomeGuidance {
				err = &NavigationalError{
					Err:        err,
					Suggestion: unresolvedHomeGuidance + " If HOME stays unset, also set WEFT_RUNTIME_DIR to an absolute private directory.",
				}
			}
			exitCommandError(err)
			return
		}
		rootCmd.SetContext(ctx)
		retainCommandExitScope(finish)
		defer finishMaintenanceScope(finish)
	}
	if fleetAdmin {
		executeFleetAdmin()
		return
	}

	// Install a level-honoring slog handler BEFORE bootstrapEmbeddedProxyTools
	// runs. The bootstrap pass flattens plugin schemas (FlattenPluginSchema),
	// which emits Debug-level oneOf-conflict diagnostics. Without this early
	// call the bootstrap pass runs on the Go default slog handler — which
	// ignores WEFT_LOG_LEVEL and floods normal CLI output. rawArgsVerbose
	// detects -v/--verbose from the raw args before cobra has parsed them.
	// initApp reconfigures logging once the parsed flag is authoritative.
	configureLogging(rawArgsVerbose(argv))
	// Bootstrap proxy from embedded manifest so cobra can resolve plugin
	// commands even when no .weft project exists yet.
	// Transports are nil here; the registry updates in place when
	// registerStartupPluginCommands fires below.
	if err := bootstrapEmbeddedProxyTools(argv); err != nil {
		slog.Warn("plugin proxy bootstrap failed; tool subcommands will only register after initApp",
			"error", err)
	}
	ensureDispatchCompatibilityCommand()
	// The compatibility parent installs the static dispatch subcommand after the
	// root bind above. Bind it now too, so a directly executed dispatch gets its
	// ProcessInputs from the invocation rather than capturing a fresh snapshot.
	restoreDispatch := i.bind(rootCmd)
	defer restoreDispatch()
	// When invoked inside a .weft project, boot the full App and re-register
	// the proxy with live plugin transports so dispatch routes to the wired
	// handler. No-op outside a project (commands stay bootstrap-only and fail
	// at dispatch saying no plugin is running here, which is the correct
	// behavior outside a project).
	resolved = resolveInvocation(rootCmd, argv)
	if resolved.err == nil && !resolved.lookupOnly {
		if err := pluginproxy.RejectMCPSyntax(resolved.cmd.CommandPath(), resolved.remaining); err != nil {
			if resolved.cmd == gateRunCmd {
				finalizeGateError(err, resolved.remaining)
			}
			exitCommandError(err)
		}
	}
	if err := registerStartupPluginCommands(resolved, selectedDB, explicitDB, i.inputs); err != nil {
		var navigation *NavigationalError
		if !errors.As(err, &navigation) {
			emitPluginFailureDiagnostics(os.Stderr, err, true)
		}
		if cliApp != nil {
			_ = cliApp.Close()
			cliApp = nil
		}
		exitCommandError(err)
	}
	// Gate the capability-scoped command clusters (worker/scheduler and their
	// subcommands) against the active daemon provider's DECLARED capabilities
	// BEFORE cobra resolves the command path, so an unadvertised cluster is
	// hidden from --help/completion and rejected on direct invocation. Runs for
	// every invocation — including bare `weft --help`, where the full App is not
	// built — because the capability set is resolved from manifests via
	// discovery, independent of App boot.
	applyClusterCapabilityGates(rootCmd, clusterCapabilities(projectRoot()))
	restoreContexts := preserveCommandContexts(rootCmd)
	defer restoreContexts()
	if cmd, err := rootCmd.ExecuteC(); err != nil {
		resolved = resolveInvocation(rootCmd, argv)
		if foreground, format := foregroundDispatchFormat(resolved); cmd == tasksDispatchCmd && foreground {
			var observed *DispatchExitError
			if !errors.As(err, &observed) {
				err = renderDispatchAs(format, rootCmd.OutOrStdout(), dispatch.DispatchOutcome{}, dispatch.InvalidAdhocInput(err))
			}
		}
		emitPluginFailureDiagnostics(os.Stderr, err, false)
		if cliApp != nil {
			_ = cliApp.Close()
			cliApp = nil
		}
		if cmd == reconcileCmd {
			err = reconcileFailure(cmd, err)
		}
		if cmd == gateRunCmd {
			finalizeGateError(err, resolved.remaining)
		}
		exitCommandError(err)
	}
}

func exitCommandError(err error) {
	fmt.Fprintf(os.Stderr, "Error: %s\n", err)
	exitCLIProcess(commandExitCode(err), false)
}

func commandExitCode(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		if interrupted, ok := coded.(*DispatchExitError); ok && interrupted.Outcome == "interrupted" && interrupted.Code == 130 {
			return 130
		}
		if code := coded.ExitCode(); code >= 1 && code <= 125 {
			return code
		}
	}
	return 1
}

// versionCmd prints version information.
var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the version of weft",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Fprintf(cmd.OutOrStdout(), "weft version %s\n", effectiveVersion())
	},
}

// mcpCmd starts the MCP JSON-RPC server over stdio.
var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Start MCP server over stdio",
	Long: `Start a Model Context Protocol server communicating via JSON-RPC over stdin/stdout.

With --docs-only the server registers only the documentation tool. It starts no
App, store or plugin subprocess, does not enroll in the maintenance journal, and
writes nothing; this is the mode a sandboxed engine uses for context lookup.`,
	RunE: func(cmd *cobra.Command, args []string) error { return newInvocation().runMCP(cmd, args) },
}

func (i invocation) runDocsOnlyMCP(cmd *cobra.Command) error {
	// Register plugin bundle docs through the read-only discovery path, which
	// never materializes the bundled-binary cache. No App, store or plugin
	// subprocess is started, and no maintenance cohort is enrolled.
	ensurePluginDocsRegistered()
	disabled, err := plugin.ResolveDisabledSet(projectRoot(), nil)
	if err != nil {
		return err
	}
	overrideDir := ""
	if root := projectRoot(); root != "" {
		overrideDir = filepath.Join(root, ".weft", "docs")
	}
	tool := mcp.NewDocsToolWithDisabled(overrideDir, disabled)
	return mcp.RunDocsOnly(cmd.Context(), effectiveVersion(), tool)
}

// refreshRootVersion binds the effective version onto the root command so
// Cobra's --version flag reports the same value as `weft version` and the MCP
// server, including on a go-install build that never ran -ldflags.
func refreshRootVersion() { rootCmd.Version = effectiveVersion() }

func (i invocation) runMCP(cmd *cobra.Command, args []string) error {
	if docsOnlyMCPCommand(cmd) {
		return i.runDocsOnlyMCP(cmd)
	}
	location := projectFor(i.inputs)
	root := location.root
	resolved, err := config.Resolve(root)
	if err != nil {
		ctx, cancel := context.WithCancel(cmd.Context())
		defer cancel()
		return mcp.RunDegraded(ctx, effectiveVersion(), fmt.Errorf("loading config: %w", err))
	}

	ctx := app.WithCanonicalStorePolicy(cmd.Context(), true)
	store, apiURL := "", ""
	if root == "" {
		var blockedTools []mcp.Tool
		for _, blocked := range location.rejectedTools() {
			blockedTools = append(blockedTools, mcp.RefuseProjectTool(blocked.definition, blocked.refusal))
		}
		ctx = app.WithNoProjectStore(ctx, location.storeRefusal(""), blockedTools...)
	} else {
		store, apiURL = dbPath(), getAPIURL()
		if location.empty != nil {
			ctx = app.WithProjectWriteAdmission(ctx, location.prepareWrite)
		}
	}

	apiKey, _ := i.inputs.LookupEnv("WEFT_API_KEY")

	// Build capability registry and register initial capabilities.
	capReg := capability.New()

	// Register local storage capability (always available at startup).
	capReg.Register(capability.Capability{
		Name: "storage:local", Category: capability.Storage,
		Trust: capability.TrustLocal, Source: "core",
		Label: "Data stored in local SQLite database",
	})

	// Declare before plugin boot so all handshakes carry the host lifetime.
	plugin.DeclareHostPersistent()

	// The MCP server serves BOTH quest and SDLC tools in one long-lived App;
	// it still validates a selected plugin store. With no storage owner, the
	// persistent posture serves core tools and taskless ad hoc dispatch.
	application, err := app.NewWithContext(ctx, store, root, resolved, nil, apiURL, apiKey, capReg, true, false, explicitDBSelection(), i.inputs)
	if err != nil {
		// Start in degraded mode so the MCP connection stays alive
		// and can report the error to the LLM instead of silently
		// failing to connect.
		ctx, cancel := context.WithCancel(cmd.Context())
		defer cancel()
		return mcp.RunDegraded(ctx, effectiveVersion(), fmt.Errorf("initializing application: %w", err))
	}
	defer func() { _ = application.Close() }()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Switch to the ownership-aware entry point so the MCP server emits
	// notifications/tools/list_changed when login/logout flips component
	// ownership. application.MCPTools is recomputed each refresh under the
	// App's lock.
	return mcp.RunWithOwnershipAwareTools(ctx, effectiveVersion(), application.MCPTools, application.CapabilityRegistry(), application, i.inputs.Paths)
}
