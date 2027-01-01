package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/auth"
	coreplugin "wefthq.dev/weft/core/plugin"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// appDiscoverProcessProvider is a test seam for boot-time process discovery.
var appDiscoverProcessProvider = plugin.DiscoverBundledProcessProviderExcluding

// App is the composition root that wires storage, services, and tools together.
// It owns the lifecycle of all components.
type App struct {
	reconcileResolver    *process.ProcessResolver
	maintenanceContext   context.Context
	maintenanceFinish    func() error
	processInputs        runtimepath.ProcessInputs
	configTool           *mcp.ConfigTool
	authTool             *mcp.AuthTool
	docsTool             *mcp.DocsTool
	daemonTool           *mcp.DaemonTool
	enginesTool          *mcp.EnginesTool
	workerTool           *mcp.WorkerTool
	workerLiveness       *consumerliveness.Reader
	pendingEscalations   *escalation.PendingReader
	escalationStore      io.Closer
	hasCodeReviewGate    bool
	authClient           auth.Client
	pluginManager        *plugin.PluginManager
	pluginConfigSnapshot coreplugin.ConfigSnapshot
	coreTools            []mcp.Tool // core tools always registered
	pluginTools          []mcp.Tool // dynamically registered tools from plugin bundles, including weft-local
	capabilityRegistry   *capability.Registry
	componentRouter      *plugin.ComponentRouter
	daemonRouter         *plugin.ComponentRouter

	// questFirer mirrors successful mutating quest actions to the component
	// advertising the quest:activity-sink capability (the cloud plugin's
	// fire-only `quest_events` sink). nil when the runtime cannot reach a cloud
	// sink (no apiURL/auth, or no project root for a strand id) — in which case
	// the quest tool is left undecorated. strandID is the neutral correlation id
	// stamped onto each fired event. Both are captured at boot and reused by
	// refreshPluginTools so re-decoration survives ownership flips.
	questFirer mcp.QuestFirer
	strandID   string

	// coreQuestBackend is the host-core-owned lazy quest store backing the
	// interactive quest tool. It resolves quest.db BESIDE the effective project
	// DB (honoring WEFT_DB) and opens on first quest call. nil when no project
	// context was resolved. Closed in Close() after plugins are shut down (a
	// no-op when the store was never opened).
	coreQuestBackend *lazyQuestBackend

	// coreBundleTools are host-core-owned bundle tools (e.g. the interactive
	// quest tool) merged into both the MCP catalog and the CLI proxy selection.
	// They carry CoreSourceRank so they win DedupeActiveBundleToolsByOwnerRank
	// over a same-named plugin tool. Scoped to this App instance.
	coreBundleTools []ActiveBundleTool

	// helpDivergenceWarnings tracks tool names already reported by CLI registration.
	helpDivergenceWarnings sync.Map

	noProjectStore      *plugin.ProtocolError
	prepareProjectWrite func() error

	// toolsMu guards pluginTools across refresh + MCPTools() reads.
	toolsMu sync.RWMutex

	// toolsListeners are notified after every plugin-ownership-driven
	// catalog refresh. Unsubscribes fully remove entries so churn does not
	// grow the collection; invocation order is unspecified.
	toolsListeners      map[int]func()
	nextToolsListenerID int

	// heartbeats holds the HeartbeatDispatchers started for active stdio
	// plugins, keyed by plugin name. Stopped in Close() before the plugin
	// manager is shut down, and stopped+replaced per-plugin on ReloadPlugin
	// (which re-spawns the transport, invalidating the prior dispatcher).
	// heartbeatsMu guards the map: ReloadPlugin mutates it concurrently with
	// other requests and with Close, so reads/writes must be synchronized.
	heartbeats   map[string]*plugin.HeartbeatDispatcher
	heartbeatsMu sync.Mutex
}

// pluginResult holds the outputs of plugin initialization.
type pluginResult struct {
	bootErr         error
	canonicalAbsent bool
	pluginMgr       *plugin.PluginManager
	toolsHandler    *plugin.ToolsHandler
	configSnapshot  coreplugin.ConfigSnapshot
	// heartbeats holds the HeartbeatDispatchers started for active stdio
	// plugins, keyed by plugin name. Callers are responsible for calling Stop
	// on each before exit. Nil if no heartbeats were started (embedded-only boot).
	heartbeats map[string]*plugin.HeartbeatDispatcher
}

// serviceBundle holds all the services and tools created during service initialization.
type serviceBundle struct {
	dispatchDeps      mcp.DispatchDeps
	sessionBeginner   mcp.WorkSessionBeginner
	prereqPolicy      mcp.PrerequisitePolicyFunc
	hasCodeReviewGate bool
	// provenanceReporter is the work-session ProvenanceReporter. Wired into auth and worker observations.
	// after both tools are constructed. nil when no gate-providing plugin is active
	// (status surfaces omit the provenance fields).
	provenanceReporter provenance.ProvenanceReporter
}

// coreToolsResult holds the outputs of core (config, auth, docs) MCP tool
// initialization.
type coreToolsResult struct {
	configTool *mcp.ConfigTool
	authTool   *mcp.AuthTool
	docsTool   *mcp.DocsTool
}

// New creates a fully wired App. It opens the SQLite database at dbPath,
// constructs the service layer, and creates all MCP tools.
// projectRoot is the project root directory (used for config and export paths).
// cfg is the project configuration (mode, export settings, etc.).
// capReg is the capability registry, pre-populated by the caller with startup
// capabilities.
// authClient is optional; if nil, the auth tool is still registered but returns
// "not configured" on login. When non-nil, it is also used as the TokenProvider
// for cloud API requests.
// apiURL is optional; if non-empty, cloud features are enabled.
// apiKey is optional; when set, cloud requests use X-API-Key auth (preferred
// over Bearer token). This removes the need for login or tenant headers.
//
// New defaults the storage-readiness posture to required (see NewWithContext's
// requireStorageReady) to preserve every existing caller's semantics.
func New(dbPath, projectRoot string, resolved *config.ResolvedConfig, authClient auth.Client, apiURL, apiKey string, capReg *capability.Registry) (*App, error) {
	return NewWithContext(context.Background(), dbPath, projectRoot, resolved, authClient, apiURL, apiKey, capReg, true, false, false)
}

// NewWithContext creates a fully wired App. Auth state is plugin-owned; the
// context remains in the signature for callers that share construction flow
// with context-aware startup paths.
//
// requireStorageReady enforces selected-provider validation. Single-verb callers
// retain a boot probe; the persistent read posture supplied through
// WithCanonicalStorePolicy makes readiness stat-only and defers database errors
// to storage requests. Invocations served by separately owned storage pass false,
// keeping the selected plugin store untouched.
//
// isReadVerb marks a single CLI read, rather than the lifetime of a persistent
// process that must also serve independent tools and later writes.
// explicitDB distinguishes operator selection (--db or nonempty WEFT_DB) from
// a resolved default; only provider-storage invocations enforce that selection.
func NewWithContext(ctx context.Context, dbPath, projectRoot string, resolved *config.ResolvedConfig, authClient auth.Client, apiURL, apiKey string, capReg *capability.Registry, requireStorageReady, isReadVerb, explicitDB bool, supplied ...runtimepath.ProcessInputs) (*App, error) {
	inputs := runtimepath.ProcessInputs{}
	if len(supplied) > 0 {
		inputs = supplied[0].Clone()
	} else {
		inputs = runtimepath.CaptureProcess()
	}
	runtimeInputs := inputs.Paths
	ctx, finish, scopeErr := maintenance.StartHost(ctx, projectRoot, "application", runtimeInputs)
	if scopeErr != nil {
		return nil, scopeErr
	}
	transferred := false
	defer func() {
		if !transferred {
			if err := finish(); err != nil {
				slog.Error("application cohort close failed", "error", err)
			}
		}
	}()
	cfg := resolved.Config

	admission, _ := ctx.Value(noProjectStoreKey{}).(projectlessAdmission)
	noProject := admission.refusal
	prepareProjectWrite, _ := ctx.Value(projectWriteAdmissionKey{}).(func() error)
	policy, _ := ctx.Value(canonicalStorePolicyKey{}).(*canonicalStorePolicy)
	if noProject != nil || !requireStorageReady && policy != nil && policy.standalone == nil {
		policy = nil
	}
	var static [][]plugin.DiscoveredPlugin
	if noProject != nil {
		inventory, err := discoverProjectlessPlugins()
		if err != nil {
			return nil, err
		}
		static = append(static, inventory)
	}
	pr := initPlugins(ctx, dbPath, projectRoot, cfg, apiURL, capReg, policy, static...)
	bootSucceeded := false
	defer func() {
		if bootSucceeded {
			return
		}
		// Any post-spawn construction failure tears down plugin subprocesses.
		// On success, ownership transfers to App.Close.
		for _, hb := range pr.heartbeats {
			hb.Stop()
		}
		if pr.pluginMgr != nil {
			_ = pr.pluginMgr.Close()
		}
	}()
	if pr.bootErr != nil {
		return nil, fmt.Errorf("booting plugins: %w", pr.bootErr)
	}
	apiURL = resolvedAppAPIURL(apiURL, pr.configSnapshot)
	if err := activateByManifest(pr.pluginMgr, pr.configSnapshot, capReg); err != nil {
		return nil, fmt.Errorf("activating plugins from manifest: %w", err)
	}
	if noProject == nil {
		extractActiveMetaWorkflows(pr.pluginMgr, projectRoot)
	}

	// Seed host-side provenance classification from the active plugin's
	// declared manifest vocabulary (bundle.metadata.producer_names /
	// review_kinds). Host review rendering (MCP + CLI) normalizes source
	// strings through internal/provenance, which carries no domain literals
	// of its own — without this seed every producer classifies as unknown.
	seedVocab := pr.pluginMgr.ActivePluginVocabulary()
	if seedVocab == nil {
		seedVocab = plugin.BundledPluginVocabulary()
	}
	if err := mcp.ValidatePluginVocabulary(seedVocab, activeVocabularyConsumers(pr.pluginMgr)); err != nil {
		return nil, err
	}
	pluginruntime.SeedProvenanceFromVocabulary(seedVocab)

	componentRouter := plugin.NewComponentRouter(pr.pluginMgr)

	authClient, err := initializeAuthClient(componentRouter, authClient, apiURL)
	if err != nil {
		return nil, err
	}

	canCloud := apiURL != "" && (apiKey != "" || authClient != nil)

	// Persistent hosts also serve core-owned tools and ad hoc execution. No
	// selected storage owner is legitimate there; a failed selected provider is
	// still a boot failure, and storage-requiring single verbs retain the guard.
	persistent := policy != nil && policy.allowAbsentReads && !isReadVerb
	coreRead, _ := ctx.Value(coreReadBootKey{}).(bool)
	storagePresent := componentRouter.HasStorageProvider()
	if noProject == nil {
		if err := ensureHostStorage(componentRouter, pr.pluginMgr, persistent || coreRead, plugin.DisabledSetFromConfig(cfg.PluginsDisabled)); err != nil {
			if missing := pr.pluginMgr.RequireBundledRuntime("storage"); missing != nil {
				return nil, errors.Join(missing, err)
			}
			return nil, err
		}
		if !requireStorageReady && explicitDB && policy != nil && policy.standalone != nil {
			if err := validateExplicitStorageSelection(componentRouter); err != nil {
				return nil, err
			}
		}
		if requireStorageReady && (!persistent || storagePresent) {
			if err := prepareStorageReadiness(componentRouter, dbPath, projectRoot, isReadVerb, explicitDB, pr.canonicalAbsent, persistent, os.Stat); err != nil {
				return nil, err
			}
		}
	}

	disabled := plugin.DisabledSetFromConfig(cfg.PluginsDisabled)
	var processProvider process.ProcessProvider
	var providerErr error
	var sb serviceBundle
	daemonRouter, err := ResolveDaemonRouting(componentRouter)
	if err != nil {
		if missing := pr.pluginMgr.RequireBundledRuntime("daemon"); missing != nil && !plugin.IsDaemonRestartRequired(err) {
			return nil, errors.Join(missing, err)
		}
		return nil, err
	}
	if noProject == nil {
		processProvider, providerErr = appDiscoverProcessProvider(projectRoot, disabled)
		sb, err = initServices(projectRoot, cfg, pr.pluginMgr, daemonRouter, processProvider, providerErr)
		if err != nil {
			return nil, err
		}
	} else {
		processProvider, providerErr = plugin.NewBundledProcessProviderExcluding(static[0], disabled)
	}

	// Wire the OwnershipListener that drops loser-owned tool handler
	// registrations whenever Reconcile flips ownership (e.g. a plugin reload
	// changes the precedence-resolved owner). Without this listener a former
	// owner's tool registrations would collide with the new owner's entries.
	registerOwnershipFlipListener(pr.pluginMgr, pr.toolsHandler)
	// A separate listener refreshes the bundle.Tools[] catalog
	// (App.pluginTools) whenever ownership flips. Together with the MCP
	// server's notifications/tools/list_changed emission, this delivers
	// hot-reload to the connected client without a reconnect.

	qr := initCoreMCPTools(projectRoot, resolved, cfg, authClient, apiURL, componentRouter, pr.pluginMgr, capReg, static...)

	// Wire the host-core-owned interactive quest tool (served from the core
	// quest.db store, not the weft-local SDLC store). Registering it BEFORE
	// loadPluginBundles means SelectActiveBundleTools includes it and
	// DedupeActiveBundleToolsByOwnerRank resolves the `quest` name in favor of
	// core (CoreSourceRank > any plugin rank) — so core takes authority for the
	// quest tool on both the CLI and MCP surfaces even if a plugin were to
	// declare its own quest bundle tool. (The bundled weft-local declares none:
	// quest ownership moved to core in the storage bounded-context split, so core
	// is the sole quest provider.) Quest events are journaled to
	// quest_journal ONLY (no SDLC work_logs). The store path is resolved BESIDE
	// the effective project DB (honoring WEFT_DB) and opened lazily on first
	// quest call; when no project context is resolvable the tool is not
	// registered and no quest.db is created.
	coreQuestTool, coreQuestBackend, err := buildCoreQuestBundleTool(dbPath, projectRoot)
	if err != nil {
		// The bootSucceeded=false defer above already tears down the plugin
		// manager (and stops heartbeats); returning here lets it run. An explicit
		// Close() here would double-close the manager and skip heartbeat cleanup.
		return nil, err
	}
	var coreBundleTools []ActiveBundleTool
	if coreQuestBackend != nil {
		coreBundleTools = append(coreBundleTools, coreQuestTool)
	}

	var pluginTools []mcp.Tool
	if noProject != nil {
		registerInventoryDocs(static[0], qr.docsTool, cfg.PluginsDisabled)
		pluginTools, err = projectlessBundleTools(static[0], cfg.PluginsDisabled, noProject, admission.blocked)
		if err != nil {
			return nil, err
		}
		qr.configTool.SetNoProjectStore(noProject)
	} else {
		RegisterManagedPluginDocs(pr.pluginMgr, qr.docsTool, cfg.PluginsDisabled, projectRoot)
		pluginTools = loadPluginBundles(pr.pluginMgr, cfg.PluginsDisabled, coreBundleTools)
	}

	// Wire host-owned cloud quest activity mirroring. The interactive `quest`
	// tool is core-owned in every mode: buildCoreQuestBundleTool registered it
	// above with CoreSourceRank, so DedupeActiveBundleToolsByOwnerRank resolves
	// the `quest` name to core (weft-local declares neither the quest tool nor a
	// quest component). This only decorates that core quest tool so a SUCCESSFUL
	// mutating action also fires a fire-and-forget event to the component
	// advertising the quest:activity-sink capability (the cloud plugin's
	// fire-only `quest_events` sink in cloud mode). Gated at construction on a
	// cloud-capable runtime + a project root for the strand id, matching the
	// pre-#703 dispatcher.
	questFirer, strandID := buildQuestMirror(canCloud, projectRoot, componentRouter)
	pluginTools = decorateQuestMirror(pluginTools, questFirer, strandID)

	var execution executionTools
	if noProject != nil {
		execution = initProjectlessExecutors(processProvider, providerErr, runtimeInputs, noProject)
	} else {
		execution = initExecutors(projectRoot, adhocSourceRoot(ctx), sb.dispatchDeps, sb.sessionBeginner, sb.prereqPolicy, sb.provenanceReporter, daemonRouter, processProvider, providerErr, runtimeInputs)
	}

	// Auth and the worker registry view share the work-session provenance reporter.
	if sb.provenanceReporter != nil {
		qr.authTool.SetProvenanceReporter(sb.provenanceReporter)
	}

	a := &App{
		maintenanceContext: ctx, maintenanceFinish: finish,
		noProjectStore: noProject, prepareProjectWrite: prepareProjectWrite,
		processInputs:        inputs.Clone(),
		configTool:           qr.configTool,
		authTool:             qr.authTool,
		docsTool:             qr.docsTool,
		daemonTool:           execution.daemon,
		enginesTool:          execution.engines,
		workerTool:           execution.worker,
		workerLiveness:       execution.liveness,
		pendingEscalations:   execution.pendingEscalations,
		escalationStore:      execution.escalationStore,
		hasCodeReviewGate:    sb.hasCodeReviewGate,
		authClient:           authClient,
		pluginManager:        pr.pluginMgr,
		pluginConfigSnapshot: pr.configSnapshot,
		coreTools:            []mcp.Tool{qr.configTool},
		pluginTools:          pluginTools,
		capabilityRegistry:   capReg,
		componentRouter:      componentRouter,
		daemonRouter:         daemonRouter,
		reconcileResolver:    execution.resolver,
		questFirer:           questFirer,
		strandID:             strandID,
		coreQuestBackend:     coreQuestBackend,
		coreBundleTools:      coreBundleTools,
		heartbeats:           pr.heartbeats,
	}
	qr.authTool.SetOnLoginSuccess(func() error {
		return registerManifestCapabilitiesOnLogin(a.pluginManager, a.capabilityRegistry, a.refreshPluginTools)
	})
	// Wire the plugin reload primitive into the config tool. The mcp
	// `config action=reload_plugin name=<name>` action calls back into
	// the App, which re-spawns the plugin's stdio child + refreshes the
	// tool catalog so notifications/tools/list_changed reaches the
	// connected client without a session restart.
	qr.configTool.SetPluginReloader(func(name string) (*mcp.PluginReloadResult, error) {
		res, err := a.ReloadPlugin(name)
		if err != nil {
			return nil, err
		}
		return &mcp.PluginReloadResult{
			Plugin:                res.Plugin,
			NewVersion:            res.NewVersion,
			PreviouslyActiveComps: res.PreviouslyActiveComps,
			ReactivatedComps:      res.ReactivatedComps,
		}, nil
	})
	// Hot-reload subscription: refresh App.pluginTools whenever
	// PluginManager.Reconcile changes ownership. The MCP server consumes
	// the OnToolsChanged listener stream to publish
	// notifications/tools/list_changed downstream.
	pr.pluginMgr.OnOwnershipChange(func(_ []plugin.OwnershipChange) {
		// Order matters: register the new owner's capabilities BEFORE
		// firing the OnToolsChanged listeners. The MCP server filters
		// the new tool catalog through the capability registry, so a
		// notify-then-register order produces one intermediate catalog
		// publish with stale capability filtering, then a second
		// publish when capability.Registry.OnChange fires. Doing
		// caps-first means the single notify in refreshPluginTools
		// already sees the corrected registry.
		registerManifestCapabilitiesOnOwnershipChange(pr.pluginMgr, capReg, a.refreshPluginTools)
	})
	bootSucceeded = true
	transferred = true
	return a, nil
}

func resolvedAppAPIURL(apiURL string, snapshot coreplugin.ConfigSnapshot) string {
	if apiURL != "" {
		return apiURL
	}
	if snapshot.Has("auth.api_url") {
		return snapshot.String("auth.api_url")
	}
	return ""
}

func initializeAuthClient(componentRouter *plugin.ComponentRouter, authClient auth.Client, apiURL string) (auth.Client, error) {
	if authClient != nil {
		return authClient, nil
	}

	if componentRouter != nil && componentRouter.HasAuthProvider() {
		slog.Info("plugin auth client wired")
		return plugin.NewPluginAuthClient(componentRouter, apiURL), nil
	}
	return nil, nil
}

func ensureStorageProvider(componentRouter *plugin.ComponentRouter) error {
	if componentRouter == nil || !componentRouter.HasStorageProvider() {
		return fmt.Errorf("no storage backend available: no active plugin provides the storage component (install and enable a storage-providing plugin)")
	}
	return nil
}

// storageReadinessProbeTimeout bounds the boot-time storage readiness probe so
// a wedged local backend cannot hang startup. A healthy local SQLite
// open/migrate finishes in milliseconds; this is generous headroom. The plugin's
// own wire deadline is probe start + this timeout.
const storageReadinessProbeTimeout = 15 * time.Second

// storageReadinessProbeGrace is the fixed margin the host waits past the
// plugin's wire deadline for an answer already on its way. The host context
// outlives the wire deadline by exactly this grace so a typed provider error
// that arrives at the wire deadline is returned instead of the host's own
// context deadline.
const storageReadinessProbeGrace = 500 * time.Millisecond

// probeStorageReadiness issues one cheap, entity-neutral readiness call against
// the active storage provider so a backing store that cannot be opened (e.g. an
// incompatible/foreign local SQLite database) fails the boot with the provider's
// clear, actionable error instead of constructing a partial runtime that only
// fails on the first storage call.
//
// The probe routes the neutral storage readiness method (StorageMethodPing)
// through the ComponentRouter. It names NO plugin-owned entity: core startup
// owns no domain vocabulary, so a valid non-SDLC storage backend (one without a
// "projects" or any other domain entity) boots successfully. A provider serves
// readiness by forcing its (possibly lazy) store to open and returning success;
// a store that fails to open returns the open error, surfaced so the operator
// sees the underlying guidance (e.g. "incompatible local database … move it
// aside or export+reimport").
//
// A provider that does not implement the readiness method returns a NOT_FOUND
// protocol error. That means "readiness not declared", not "store broken", so
// the probe degrades gracefully (boot proceeds) rather than fail-closing a
// healthy backend that simply has not opted into the readiness contract.
//
// The plugin's wire deadline is frozen at probe start + storageReadinessProbeTimeout
// and carried on the wire. The host context outlives it by storageReadinessProbeGrace
// so a typed provider error that lands at the wire deadline is returned; only an
// answer that never arrives is reported as an unanswered ping.
func probeStorageReadiness(componentRouter *plugin.ComponentRouter) error {
	return probeStorageReadinessWithin(componentRouter, storageReadinessProbeTimeout, storageReadinessProbeGrace)
}

func probeStorageReadinessWithin(componentRouter *plugin.ComponentRouter, timeout, grace time.Duration) error {
	if componentRouter == nil {
		return nil
	}
	// Only probe a local (stdio) storage backend. Such a backend opens an
	// on-disk store synchronously, so a broken/incompatible store is a
	// deterministic boot failure worth catching eagerly. A remote (http) cloud
	// backend's reachability is transient — a connection blip at boot must not
	// fail-close the whole runtime (this matches pre-lazy behavior, where cloud
	// mode never opened the local store and never required the cloud endpoint to
	// be reachable at construction time).
	if componentRouter.StorageProviderTransport() != "stdio" {
		return nil
	}
	// Bound the probe so a wedged stdio backend cannot hang boot indefinitely.
	// The plugin keeps its own wire deadline (probe start + timeout); the host
	// waits a fixed grace beyond it for an answer already on its way.
	start := time.Now()
	wire := start.Add(timeout)
	hostCtx, cancel := context.WithDeadline(context.Background(), wire.Add(grace))
	defer cancel()
	ctx := plugin.WithWireDeadline(hostCtx, wire)
	client := storageclient.New(componentRouter)
	if _, err := client.Send(ctx, plugin.StorageMethodPing, plugin.StorageReadinessRequest{}); err != nil {
		if storageReadinessUnsupported(err) {
			// The active provider does not implement the neutral readiness
			// method. A storage backend without a declared readiness operation
			// must not fail boot — there is no entity-named call we are willing
			// to fall back to (that would re-introduce domain knowledge into
			// core), so skip the probe and let the first real storage call
			// surface any backing-store error.
			return nil
		}
		// A timeout with the host context already expired means no answer arrived
		// within the grace: report what the plugin was waiting on and whether its
		// process was still alive. Any answer that did arrive inside the grace is
		// wrapped below exactly as before.
		if errors.Is(err, context.DeadlineExceeded) && hostCtx.Err() != nil {
			name, status := componentRouter.StorageProviderProcess()
			return fmt.Errorf("no storage backend available: storage readiness ping to plugin %q was unanswered after %s (%s): %w",
				name, time.Since(start).Round(time.Millisecond), storageReadinessProcessFact(status), context.DeadlineExceeded)
		}
		// Surface the canonical no-storage guard phrasing (so boot fails closed
		// consistently with the missing-provider case) while preserving the
		// provider's underlying, actionable detail (e.g. the incompatible-DB
		// guidance) for the operator.
		return fmt.Errorf("no storage backend available: %w", err)
	}
	return nil
}

// storageReadinessProcessFact renders the process snapshot attached to an
// unanswered-ping error. A transport that cannot report a process contributes
// no pid.
func storageReadinessProcessFact(status plugin.ProcessStatus) string {
	if !status.Known {
		return "process state unknown"
	}
	state := "exited"
	if status.Alive {
		state = "alive"
	}
	return fmt.Sprintf("pid %d, process %s", status.PID, state)
}

// storageReadinessUnsupported reports whether err means the active storage
// provider does not serve the neutral readiness method (so the boot probe should
// degrade gracefully) rather than that the backing store is broken. Providers
// signal "method not served" two equivalent ways:
//
//   - the canonical NOT_FOUND code — an in-process provider with no handler
//     registered for the (component, method) pair, which the storage client maps
//     to apperrors.ErrNotFound; and
//   - the StorageReadinessUnsupportedCode ("UNSUPPORTED_METHOD") — a provider
//     (e.g. the cloud storage backend) that gates incoming methods against a
//     fixed catalog and rejects one it does not implement.
//
// Neither proves the store is unusable, so the probe skips. Any other error
// (e.g. INTERNAL_ERROR from a provider that ran the check against an
// incompatible database) fails boot closed.
func storageReadinessUnsupported(err error) bool {
	if errors.Is(err, apperrors.ErrNotFound) {
		return true
	}
	var pe *plugin.ProtocolError
	if errors.As(err, &pe) {
		return pe.Code == plugin.StorageReadinessUnsupportedCode
	}
	return false
}

// CapabilityRegistry returns the capability registry for use by the MCP server.
func (a *App) CapabilityRegistry() *capability.Registry {
	return a.capabilityRegistry
}

// MCPTools returns all MCP tools provided by the application.
// The auth tool is always included — it returns "not configured" on login
// when no auth client is available, but remains discoverable for tool listing.
//
// Returns a snapshot under a read lock so concurrent catalog refreshes
// (driven by plugin ownership flips) do not race with the MCP server's
// SetTools call.
func (a *App) MCPTools() []mcp.Tool {
	a.toolsMu.RLock()
	defer a.toolsMu.RUnlock()
	// Platform tools (always present in core).
	tools := []mcp.Tool{a.authTool, a.docsTool, a.daemonTool, a.workerTool}
	if a.enginesTool != nil {
		tools = append(tools, a.enginesTool)
	}
	// Core platform/domain-neutral tools registered by the host.
	tools = append(tools, a.coreTools...)
	if a.noProjectStore != nil {
		for _, blocked := range a.pluginTools {
			name := blocked.Definition().Name
			if !slices.ContainsFunc(tools, func(tool mcp.Tool) bool { return tool.Definition().Name == name }) {
				tools = append(tools, blocked)
			}
		}
		return tools
	}
	// Plugin-contributed tools are registered through PluginProxyTool,
	// including the embedded weft-local SDLC tools.
	tools = append(tools, mcp.WithProjectWriteAdmission(a.pluginTools, a.prepareProjectWrite)...)
	return tools
}

// ActiveBundleTools returns the CLI-proxy tool selection for this App: the
// plugin-selected bundle tools merged with the App's host-core-owned bundle
// tools (e.g. the interactive quest tool), collapsed by
// DedupeActiveBundleToolsByOwnerRank so a core entry supersedes a same-named
// plugin tool. The CLI proxy registers commands from this set, so `weft quest`
// routes to the core-backed transport rather than the weft-local bundle tool.
// Rejected declarations are retained through final selection so a strict
// precedence inversion carries the same refusal metadata as the MCP catalog.
//
// Scoped to this App instance (the core tools live on the App, not a global),
// so a separate App/process never leaks tools into this catalog.
func (a *App) ActiveBundleTools() []ActiveBundleTool {
	return a.ActiveBundleToolsWithDiagnostics(slog.Default())
}

// ActiveBundleToolsWithDiagnostics allows the CLI to publish help divergence
// warnings even when its general log level defaults to ERROR.
func (a *App) ActiveBundleToolsWithDiagnostics(logger *slog.Logger) []ActiveBundleTool {
	return selectFinalBundleToolsWithDiagnostics(a.pluginManager, nil, a.coreBundleTools, func(d catalogHelpDivergence, serving ActiveBundleTool) {
		a.warnHelpDispatchDivergence(logger, d, serving)
	})
}

// OnToolsChanged registers fn to be called after every plugin-ownership-
// driven tool catalog refresh. The MCP server wires this so it can call
// SetTools to publish notifications/tools/list_changed without a reconnect.
// Returns an unsubscribe func.
//
// Implements mcp.OwnershipNotifier — the server depends on the abstraction,
// not on App.
func (a *App) OnToolsChanged(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	a.toolsMu.Lock()
	if a.toolsListeners == nil {
		a.toolsListeners = make(map[int]func())
	}
	id := a.nextToolsListenerID
	a.nextToolsListenerID++
	a.toolsListeners[id] = fn
	a.toolsMu.Unlock()
	return func() {
		a.toolsMu.Lock()
		defer a.toolsMu.Unlock()
		delete(a.toolsListeners, id)
	}
}

// refreshPluginTools rebuilds the plugin-contributed portion of the tool
// catalog by re-running ONLY the bundle.Tools[] loader against the current
// ownership snapshot, then notifies every OnToolsChanged listener.
//
// Documentation has its own bounded request-time refresh of registered manifests.
// Component ownership flips do not reload documentation or rediscover its inventory.
//
// Workflow YAMLs (loaded via plugin.DiscoverBundledProcessProviderExcluding)
// are immutable for the lifetime of the process and follow a separate plumbing
// path; an earlier cleanup dropped the redundant in-process workflow/skill/entity
// collection from loadPluginBundles since nothing consumed those returns.
//
// Only bundle.Tools[] is owner-gated and therefore needs re-evaluation
// when ownership flips. This is wired onto the
// PluginManager.OnOwnershipChange stream.
func (a *App) refreshPluginTools() {
	if a == nil || a.pluginManager == nil {
		return
	}
	if a.noProjectStore != nil {
		return
	}
	_ = a.daemonRouter.ValidateBindings("refresh")
	newPluginTools := loadOwnerGatedBundleTools(a.pluginManager, a.coreBundleTools)
	// Re-apply quest mirroring after an ownership flip rebuilds the proxy set.
	newPluginTools = decorateQuestMirror(newPluginTools, a.questFirer, a.strandID)

	a.toolsMu.Lock()
	a.pluginTools = newPluginTools
	listeners := make([]func(), 0, len(a.toolsListeners))
	for _, fn := range a.toolsListeners {
		listeners = append(listeners, fn)
	}
	a.toolsMu.Unlock()

	for _, fn := range listeners {
		fn()
	}
}

// Auth returns the auth client for use by CLI commands and mode detection.
func (a *App) Auth() auth.Client {
	return a.authClient
}

// AuthStatus returns the status diagnostic from the configured auth tool.
func (a *App) AuthStatus(ctx context.Context, verbose bool) (map[string]any, error) {
	return a.authTool.Status(ctx, verbose)
}

// HasAuthPlugin returns true if an active plugin provides the auth component.
// CLI auth commands use this to select their provider-backed path.
func (a *App) HasAuthPlugin() bool {
	if a.componentRouter == nil {
		return false
	}
	return a.componentRouter.HasAuthProvider()
}

// HasCodeReviewProvider reports whether the app can route code review through
// a cloud review plugin.
func (a *App) HasCodeReviewProvider() bool {
	if a.componentRouter == nil || !a.hasCodeReviewGate {
		return false
	}
	return a.componentRouter.HasReviewProvider()
}

// RunCodeReview evaluates the active plugin's code review gate through the
// configured gate service and returns the neutral core result envelope.
func (a *App) RunCodeReview(ctx context.Context, input any, root string) (*coreresult.Result, error) {
	if !a.HasCodeReviewProvider() {
		return nil, fmt.Errorf("code review unavailable: no active review provider")
	}
	gateName, _ := a.componentRouter.ReviewGateForType("code")
	return plugin.NewProcessGateRouter(a.componentRouter).EvaluateGate(ctx, &process.GateRouteRequest{
		GateName:   gateName,
		ReviewType: "code",
		Root:       root,
		Artifact:   input,
	})
}

// PluginManager returns the plugin manager for use by CLI commands.
func (a *App) PluginManager() *plugin.PluginManager {
	return a.pluginManager
}

// WorkerLivenessReader returns the app's bound queue-consumer reader.
func (a *App) WorkerLivenessReader() *consumerliveness.Reader {
	return a.workerLiveness
}

// PendingEscalationReader returns the project inbox reader shared with MCP.
func (a *App) PendingEscalationReader() *escalation.PendingReader {
	return a.pendingEscalations
}

// DaemonTool returns the daemon MCP tool so CLI commands (e.g.
// `weft tasks dispatch`) can reuse the exact enqueue implementation — hydration,
// workflow resolution, work-session tracking, prerequisite policy, and
// cloud-vs-local enqueuer selection — via DaemonTool.DispatchTask instead of
// duplicating any of it. Returns nil when no daemon tool is configured; callers
// must treat nil as "dispatch unavailable" and fail closed.
func (a *App) DaemonTool() *mcp.DaemonTool {
	if a == nil {
		return nil
	}
	return a.daemonTool
}

// DaemonComponentRouter returns the guarded boot-time component router so callers
// (e.g. `weft tasks watch`) can reach the daemon component over the stdio
// protocol instead of holding a direct C2 HTTP client. Returns nil when no
// router is configured; callers must treat nil as "daemon component
// unavailable" and fail closed.
func (a *App) DaemonComponentRouter() *plugin.ComponentRouter {
	if a == nil {
		return nil
	}
	return a.daemonRouter
}

// ReloadPlugin tears down and re-spawns the named plugin's stdio child (or
// re-creates its http transport), re-reads the manifest from disk, and
// re-activates the previously-active components. It then refreshes the host's
// plugin-tool catalog so any tool-shape changes propagate via the
// notifications/tools/list_changed channel to connected MCP clients.
//
// This is the developer-loop primitive behind `mcp__weft__config
// action=reload_plugin` (called from inside an MCP session) and the
// `weft plugin reload` CLI subcommand. It is intended for plugin authors
// iterating on a binary or manifest; it is not a general-purpose lifecycle
// API. See PluginManager.ReloadPlugin for the underlying contract (rename
// detection, embedded-plugin rejection, dependency-check policy).
func (a *App) ReloadPlugin(name string) (*plugin.ReloadResult, error) {
	if a == nil || a.pluginManager == nil {
		return nil, fmt.Errorf("plugin manager not initialised")
	}
	if a.noProjectStore != nil {
		return nil, a.noProjectStore
	}
	result, err := a.pluginManager.ReloadPlugin(name)
	if err != nil {
		return nil, err
	}
	// ReloadPlugin re-spawns the plugin transport (Deactivate -> Load ->
	// Activate), so the prior HeartbeatDispatcher now points at a dead
	// transport. Stop it and start a fresh dispatcher for the new transport so
	// monitoring follows the reload (and the stale dispatcher does not fire the
	// restart policy against the dead process).
	a.heartbeatsMu.Lock()
	if a.heartbeats != nil {
		if old, ok := a.heartbeats[name]; ok {
			old.Stop()
			delete(a.heartbeats, name)
		}
	}
	if hb := startPluginHeartbeat(a.pluginManager, name); hb != nil {
		if a.heartbeats == nil {
			a.heartbeats = make(map[string]*plugin.HeartbeatDispatcher)
		}
		a.heartbeats[name] = hb
	}
	a.heartbeatsMu.Unlock()
	// Load invalidates the publication snapshot. Reconcile before refreshing
	// capabilities or tools, even when the reload preserves all same-name owners.
	_, reconcileErr := a.pluginManager.Reconcile(a.pluginConfigSnapshot)
	if reconcileErr != nil && !errors.Is(reconcileErr, plugin.ErrCapabilityConflict) {
		slog.Warn("plugin ownership reconcile failed after reload", "plugin", name, "error", reconcileErr)
	}
	err = registerManifestCapabilitiesByOwnership(a.pluginManager, a.capabilityRegistry)
	a.refreshPluginTools()
	if errors.Is(reconcileErr, plugin.ErrCapabilityConflict) {
		return nil, reconcileErr
	}
	return result, err
}

// Close releases all resources held by the App.
func (a *App) Close() (closeErr error) {
	if a.maintenanceFinish != nil {
		closeErr = maintenance.CloseHostIntake(a.maintenanceContext)
		defer func() { closeErr = errors.Join(closeErr, a.maintenanceFinish()) }()
	}

	// Stop heartbeat dispatchers before closing plugin transports so that
	// the monitors do not fire during or after plugin shutdown.
	a.heartbeatsMu.Lock()
	for _, hb := range a.heartbeats {
		hb.Stop()
	}
	a.heartbeats = nil
	a.heartbeatsMu.Unlock()
	// Shut down plugins before closing SQLite so plugin transports
	// are terminated while the database is still available.
	if a.pluginManager != nil {
		if err := a.pluginManager.Close(); err != nil {
			slog.Warn("plugin shutdown error", "error", err)
		}
	}
	// Close core bundle transports (e.g. the in-process quest EmbeddedTransport)
	// BEFORE the store, so a late in-flight dispatch cannot reach a closed DB —
	// a closed transport fails fast instead. Mirrors the plugin-before-store
	// ordering above.
	for _, bt := range a.coreBundleTools {
		if bt.Transport != nil {
			if err := bt.Transport.Close(); err != nil {
				slog.Warn("core bundle transport close error", "tool", bt.Name, "error", err)
			}
		}
	}
	// Close the core quest store after plugins and core bundle transports are down.
	if a.coreQuestBackend != nil {
		if err := a.coreQuestBackend.close(); err != nil {
			slog.Warn("core quest store close error", "error", err)
		}
	}
	if a.escalationStore != nil {
		if err := a.escalationStore.Close(); err != nil {
			slog.Warn("escalation store close error", "error", err)
		}
	}
	return closeErr
}
