package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/worker"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/storepaths"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/workerscope"
	"wefthq.dev/weft/internal/workerlabels"
)

// runWorkerMode starts the daemon in worker mode. It discovers plugins and
// starts the WorkerLoop against either a plugin-provided remote backend or the
// local SQLite queue depending on available capabilities.
// onReady, when non-nil, is invoked only after lifecycle.Register returns
// successfully. `weft worker start` uses it to publish the worker's
// runtime-registry entry, so a detached (`-d`) parent that waits for that entry
// does not report success for a worker that dies during credential validation.
// A non-nil error from onReady aborts startup (the worker is not recorded as
// ready and exits). Setup failures before Register never invoke it.
func runWorkerMode(cmd *cobra.Command, cfg *daemon.Config, root string, verbosity executor.Verbosity, presetWorkerID string, onReady func() error, inputs runtimepath.Inputs) error {
	ctx := cmd.Context()
	if ctx == nil {
		// Direct callers bypass Cobra ExecuteC, which installs the default context.
		ctx = context.Background()
		cmd.SetContext(ctx)
	}
	ctx = executor.WithDiagnosticSanitizers(ctx, executor.DiagnosticSanitizers{
		Publication: func(original string) string {
			return redaction.SanitizeDiagnosticForPublication(original, []string{root})
		},
		SharedProbe: redaction.SanitizeDiagnosticForCache,
	})
	setup, err := prepareWorkerExecution(ctx, cfg, root, presetWorkerID, verbosity)
	if err != nil {
		return err
	}
	if setup.workspaceKind == workspaceManaged {
		ctx, err = workerCommitIdentityContext(ctx, root)
		if err != nil {
			return err
		}
	}
	setup.logCapacity()
	identity := setup.identity
	apiURL := getAPIURL()

	ctx, closeRoots, err := attachWorkerLeaseRootRegistry(ctx, identity.Labels[workerlabels.LabelShape])
	if err != nil {
		return err
	}
	defer closeRoots()
	capReg, pluginMgr, workerCredential, err := loadWorkerPlugins(ctx, root, apiURL)
	// Tear down the plugin subprocess(es) before returning. Without this the
	// worker leaked the bundled weft-local stdio subprocess on exit: a
	// short-lived run (e.g. a worker started under an already-cancelled context)
	// would return while the subprocess was still materializing its bundled
	// cache and DB, racing any caller that cleans up the project dir.
	//
	// The defer is registered BEFORE the error check on purpose:
	// loadWorkerPlugins constructs the manager up front and returns it on ALL
	// its error paths (credential selection / env-injection / root-scoped
	// derivation failures all return the live manager alongside the error). If
	// we returned on err before registering this defer, those error paths would
	// leak the already-spawned plugin subprocess. The nil guard keeps this safe
	// if loadWorkerPlugins is ever changed to return a nil manager.
	defer func() {
		if pluginMgr != nil {
			_ = pluginMgr.Close()
		}
	}()
	if missing := pluginMgr.RequireBundledRuntime("daemon", "gates"); missing != nil && !plugin.IsDaemonRestartRequired(err) {
		return errors.Join(missing, err)
	}
	if err != nil {
		return err
	}
	// The remote-worker credential backend is selected when the active daemon
	// provider advertises daemon:worker-operator (cloud trust) — the SAME
	// capability C5 already gates the worker register/refresh/revoke CLI
	// visibility on (internal/cli/cluster_gate.go). Keying both off one
	// capability means CLI visibility and credential-backend selection flip
	// together against a real cloud backend (no split-brain). The legacy
	// worker:c2/worker:remote trust names were retired with the FLEET-CLOUD
	// manifest migration.
	ownerMode, err := resolveWorkerDaemonOwner(workerDaemonRouter(pluginMgr), root)
	if err != nil {
		return err
	}
	hasRemoteWorkerOperator := ownerMode.TrustedRemoteOperator

	registry := setup.registry
	engineFactory := buildEngineFactoryFromRegistry(registry)

	activateGatePlugin(pluginMgr)
	executionCapabilities := runcomposition.NewCapabilities(workerDaemonRouter(pluginMgr))
	gateRunner := executionCapabilities.Gates

	// Consume the admitted policy selection without reselecting by shape.
	shape := identity.Labels[workerlabels.LabelShape]
	provisioner := setup.provisioner
	slog.Info("worker workspace shape selected",
		"shape", shape,
		"workspace_policy", cfg.WorkspacePolicy,
		"provisioner_kind", setup.workspaceKind.String(),
		"project_root", identity.Labels[worker.ProjectRootLabel],
	)

	workspacePolicy := capturedProcessDrainPolicy(workerDaemonRouter(pluginMgr))
	identity, err = declaredWorkerWorkspaceIdentity(identity, setup.workspaceKind, provisioner, workspacePolicy)
	if err != nil {
		return err
	}
	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		ctx,
		cfg,
		root,
		apiURL,
		hasRemoteWorkerOperator,
		identity,
		pluginMgr,
		capReg,
		workerCredential,
		os.Getenv(workercred.EnvCredentialVariable) != "",
	)
	if err != nil {
		return err
	}

	provisioner, err = bindWorkerWorkspaceAdmission(provisioner, identity, workspacePolicy, reporter)
	if err != nil {
		return err
	}

	if startupFromContext(ctx) != nil && lifecycle == nil {
		return errors.New("managed headless startup requires worker registration")
	}

	// Readiness ack is registration, not "setup finished". WorkerLoop copies
	// the lifecycle at construction and calls Register before the poll loop.
	// Wrapping here invokes onReady only after that call succeeds, and stays
	// inside internal/cli so core/worker is not given a new hook. A nil
	// lifecycle stays nil: the loop treats that as "no registration".
	if onReady != nil && lifecycle != nil {
		ready := newReadyAfterRegister(lifecycle, onReady)
		ready.startup = startupFromContext(ctx)
		lifecycle = ready
	}

	loop := newWorkerLoopWithAdmission(pluginMgr, root, leaser, reporter, identity, func(id coreworker.WorkerIdentity) *coreworker.WorkerLoop {
		return worker.NewWorkerLoop(leaser, reporter, lifecycle, engineFactory, provisioner, gateRunner,
			id, id.MaxParallel, cfg.Worker.PollInterval, cfg.Worker.BackoffMax)
	})
	switch backend := reporter.(type) {
	case *pluginWorkerBackend:
		loop.SetTerminalRejectionObserver(completionEscalationObserver(pluginMgr, backend.router))
	case *pluginWorkerCredentialBackend:
		loop.SetTerminalRejectionObserver(completionEscalationObserver(pluginMgr, backend.router))
	}
	if closer, ok := reporter.(interface{ Close() error }); ok {
		defer func() { _ = closer.Close() }()
	}

	if cs, ok := reporter.(executor.CheckpointStore); ok {
		loop.SetCheckpointStore(cs)
		slog.Info("checkpoint store initialized", "source", "remote")
	}

	// Apply the execution capabilities shared with ad hoc workflows.
	executionCapabilities.ConfigurePool(loop)

	// Register the violation classifier so gate-evaluation records the daemon
	// worker writes carry canonical violation categories (security/naming/…).
	// Classification is SDLC/provider-shaped (the cloud plugin uses Gemini), so
	// the host stays domain-neutral by routing each violation over the
	// daemon.violation_classify stdio protocol (NewPluginViolationClassifier)
	// rather than constructing an LLM client in core. When no daemon provider
	// is active the runner records violations without categories — the "core
	// has no domain" baseline (no classifier).
	if classifier := buildViolationClassifier(pluginMgr); classifier != nil {
		loop.SetClassifier(classifier)
	}

	// Register the omega data source so the runner's WEAK_ENGINE escalation
	// path can consult real per-engine omega (mean pairwise Jaccard similarity
	// of gate violation categories): an engine whose omega exceeds the
	// threshold fails the same way at every gate and is escalated on the first
	// gate rejection. Omega lives in the remote daemon provider, so the host
	// stays domain-neutral by routing over the daemon.metrics stdio protocol
	// (NewPluginOmegaQuerier, TTL-cached) rather than reaching into the remote
	// provider from core. When no daemon
	// provider is active the runner has no omega source and never triggers
	// WEAK_ENGINE — the "core has no domain" baseline.
	if omega := buildOmegaQuerier(pluginMgr); omega != nil {
		loop.SetOmegaQuerier(omega)
	}

	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	slog.Info("worker starting",
		"worker_id", identity.WorkerID,
		"api_url", apiURL,
		"worker_api_url", authconfig.AuthWorkerAPIBaseURL(root),
		"scope_id", scopeID,
		"engines", identity.Engines,
		"poll_interval", cfg.Worker.PollInterval,
		"project_root", root,
		"worker_mode", map[bool]string{true: "remote-plugin", false: "local-worker"}[hasRemoteWorkerOperator],
	)

	closeDrainObserver := installWorkerProcessDrainObserver(reporter, identity.WorkerID, root, inputs)
	defer closeDrainObserver()
	closeLossObserver := installWorkerLossObserver(loop, identity.WorkerID, root, inputs)
	defer closeLossObserver()
	eventObserver := installWorkerEventObserver(loop, cmd.OutOrStdout())
	defer func() { _ = eventObserver.Close() }()
	return loop.Run(ctx)
}

// newWorkerLoopWithAdmission projects the same selected locker into the
// registration identity and the loop. The local backend owns both grant and Ack.
func newWorkerLoopWithAdmission(manager *plugin.PluginManager, root string, leaser coreworker.TaskLeaser, reporter executor.TaskSource, identity coreworker.WorkerIdentity, build func(coreworker.WorkerIdentity) *coreworker.WorkerLoop) *coreworker.WorkerLoop {
	identity.Labels = maps.Clone(identity.Labels)
	delete(identity.Labels, daemonproto.WorkerAdmissionContractLabel)
	var locker *storeTaskLocker
	if backend, ok := leaser.(*pluginWorkerBackend); manager != nil && ok {
		if ack, ok := reporter.(*pluginWorkerBackend); ok && ack == backend {
			locker = selectWorkerTaskLocker(backend.router, root)
		}
	}
	if locker != nil {
		if identity.Labels == nil {
			identity.Labels = make(map[string]string)
		}
		identity.Labels[daemonproto.WorkerAdmissionContractLabel] = daemonproto.WorkerAdmissionBoundLockAck
	}
	loop := build(identity)
	if locker != nil {
		loop.SetTaskLocker(locker)
		slog.Info("task completion locker initialized", "source", "daemon-plugin-protocol")
	}
	return loop
}

func selectWorkerTaskLocker(router *plugin.ComponentRouter, root string) *storeTaskLocker {
	if router == nil || !router.HasDaemonProvider() {
		return nil
	}
	mode, err := resolveWorkerDaemonOwner(router, root)
	if err != nil || mode.TrustedRemoteOperator {
		return nil
	}
	return &storeTaskLocker{router: router}
}

// DaemonRouter is the routing port used by the CLI worker's protocol adapters.
type DaemonRouter = runcomposition.DaemonRouter

// buildViolationClassifier returns the violation classifier the worker loop
// installs on its WorkflowRunner, or nil when no classification source is
// available. When the plugin manager has an active daemon provider, the host
// routes each violation over the daemon.violation_classify stdio protocol via a
// domain-neutral, protocol-backed classifier — keeping internal/cli free of any
// LLM client or plugins/weft-local dependency. When no daemon provider is
// active it returns nil so the runner records violations without categories
// (core/worker's classifier-absent baseline), matching the "core has no domain"
// rule.
func buildViolationClassifier(pluginMgr *plugin.PluginManager) gate.ViolationClassifier {
	if pluginMgr != nil {
		router := workerDaemonRouter(pluginMgr)
		if router.HasDaemonProvider() {
			slog.Info("violation classifier initialized", "source", "daemon-plugin-protocol")
			return NewPluginViolationClassifier(router)
		}
	}
	slog.Warn("no daemon plugin provider; violations recorded without categories",
		"effect", "gate evaluation records carry no violation categories")
	return nil
}

// buildOmegaQuerier returns the omega data source the worker loop installs on
// its WorkflowRunner, or nil when no omega source is available. When the plugin
// manager has an active daemon provider, the host routes omega lookups over the
// daemon.metrics stdio protocol via a domain-neutral, TTL-cached,
// protocol-backed querier — keeping internal/cli free of any remote-provider
// client or plugins/weft-local dependency. When no daemon provider is active it returns
// nil so the runner never triggers WEAK_ENGINE escalation (core/worker's
// omega-absent baseline), matching the "core has no domain" rule.
func buildOmegaQuerier(pluginMgr *plugin.PluginManager) coreworker.OmegaQuerier {
	if pluginMgr != nil {
		router := workerDaemonRouter(pluginMgr)
		if router.HasDaemonProvider() {
			slog.Info("omega querier initialized", "source", "daemon-plugin-protocol")
			return NewPluginOmegaQuerier(router)
		}
	}
	slog.Warn("no daemon plugin provider; WEAK_ENGINE escalation disabled",
		"effect", "the workflow runner has no engine omega source")
	return nil
}

type workerCredentialSelection struct {
	source      workercred.Source
	sourceLabel string
	credential  workercred.Credential
	derived     bool
}

// Worker admission uses the same credential inventory as plugin attachment.
// Registration credentials retain their separate admission boundary.
var workerOperatorCredentialEnvKeys = coreplugin.CredentialEnvKeys()

// loadWorkerPlugins returns loaded plugins, capabilities, and the selected worker
// credential. Credential derivation and env injection precede daemon activation.
func loadWorkerPlugins(ctx context.Context, root, apiURL string) (*capability.Registry, *plugin.PluginManager, workerCredentialSelection, error) {
	done, scopeErr := maintenance.EnterHost(ctx, root)
	if scopeErr != nil {
		return nil, nil, workerCredentialSelection{}, scopeErr
	}
	defer finishMaintenanceScope(done)

	capReg := DaemonCapabilityRegistry
	if capReg == nil {
		capReg = capability.New()
	}
	pluginMgr := plugin.NewPluginManager()
	var selected workerCredentialSelection
	// DiscoverEnabled includes the bundled daemon provider while excluding
	// disabled plugins before any environment or credential preparation.
	discovered, discoverErr := workerPluginDiscoverEnabled(root, nil)
	snapshot := authconfig.BuildPluginConfigSnapshot(root, apiURL, nil, discovered)
	if discoverErr != nil {
		return capReg, pluginMgr, selected, discoverErr
	} else if len(discovered) > 0 {
		pluginEnv := map[string]string{"WEFT_PROJECT_ROOT": root}
		if apiURL != "" {
			pluginEnv["WEFT_API_URL"] = apiURL
		}
		for i := range discovered {
			if discovered[i].Env == nil {
				discovered[i].Env = make(map[string]string)
			}
			for k, v := range pluginEnv {
				discovered[i].Env[k] = v
			}
		}
		discovered, discoverErr = plugin.AttachWorkspaceEnvironment(discovered, root)
		if discoverErr != nil {
			return capReg, pluginMgr, selected, discoverErr
		}
		plugin.AttachLeaseRootEnvironment(discovered)
		plugin.AttachAdhocReferenceEnvironment(discovered)
		if loadErr := pluginMgr.Load(discovered); loadErr != nil {
			slog.Warn("plugin loading failed", "error", loadErr)
		} else {
			slog.Info("plugins loaded", "count", len(discovered))
		}
	}
	if err := plugin.ApplyLeaseRootEnvironment(ctx, pluginMgr); err != nil {
		return capReg, pluginMgr, selected, err
	}
	if err := plugin.ApplyAdhocReferenceEnvironment(ctx, pluginMgr, root); err != nil {
		return capReg, pluginMgr, selected, err
	}
	if selectedPath, local := daemonSelectedStore(pluginMgr, root); local {
		policy, err := storepaths.EvaluateRead(selectedPath, root, os.Stat)
		var refusal *storepaths.ExpectedStoreRefusal
		if err != nil && !errors.As(err, &refusal) {
			return capReg, pluginMgr, selected, err
		}
		plugin.ApplySelectedStoreReadPolicy(pluginMgr, policy, true)
	}

	if mp, found := pluginMgr.PreferredDeclaredPluginForComponent("daemon"); found {
		if mp.State == plugin.StateFailed {
			return capReg, pluginMgr, selected, fmt.Errorf("preferred daemon owner %s failed; refusing credential fallback", mp.Discovered.Manifest.Name)
		}
		registerWorkerDaemonManifestCapabilities(mp, capReg)
		trustedRemoteWorkerProvider := daemonPluginIsTrustedRemoteWorkerProvider(mp, root, capReg)

		var pendingDerive *pendingRootScopedCredentialDerivation
		if trustedRemoteWorkerProvider {
			preSelected, pending, err := workerSelectCredentialBeforeSpawn(root)
			if err != nil {
				return capReg, pluginMgr, workerCredentialSelection{}, err
			}
			selected = preSelected
			pendingDerive = pending
			slog.Info("remote worker credential selected for daemon plugin",
				"plugin", mp.Discovered.Manifest.Name,
				"source", preSelected.sourceLabel,
				"worker_id", preSelected.credential.WorkerID,
				"scope_id", preSelected.credential.GetScope(),
				"root_scoped", preSelected.derived,
			)
		}
		for _, loaded := range pluginMgr.AllPlugins() {
			if trustedRemoteWorkerProvider && loaded == mp {
				if err := applyRemoteWorkerCredentialEnv(loaded, root, apiURL, selected.credential); err != nil {
					return capReg, pluginMgr, workerCredentialSelection{}, err
				}
				continue
			}
			applyWorkerCredentialBlockedEnv(loaded)
		}
		// Publish ownership and activate all winning components, as scheduler boot
		// does. Credential preparation above must precede any plugin startup.
		reconcileErr, fatal := reconcileDaemonPluginOwners(pluginMgr, snapshot, "worker startup")
		if fatal != nil {
			return capReg, pluginMgr, selected, fatal
		}
		if trustedRemoteWorkerProvider && pendingDerive != nil {
			completed, err := completeRootScopedWorkerCredentialDerivation(
				ctx,
				workerDaemonRouter(pluginMgr),
				root,
				pendingDerive,
			)
			if err != nil {
				if reconcileErr != nil {
					err = fmt.Errorf("complete root-scoped worker credential derivation after plugin ownership reconcile failed (%v): %w", reconcileErr, err)
				}
				return capReg, pluginMgr, workerCredentialSelection{}, err
			}
			selected = completed
			// The plugin self-adopts the derived child for the running process.
			// Re-apply the child to the transport env so a recoverable stdio
			// restart also comes back with the final root-scoped credential.
			if err := applyRemoteWorkerCredentialEnv(mp, root, apiURL, completed.credential); err != nil {
				return capReg, pluginMgr, workerCredentialSelection{}, err
			}
		}
	} else {
		for _, loaded := range pluginMgr.AllPlugins() {
			applyWorkerCredentialBlockedEnv(loaded)
		}
	}
	return capReg, pluginMgr, selected, nil
}

func registerWorkerDaemonManifestCapabilities(mp *plugin.ManagedPlugin, reg *capability.Registry) {
	if reg == nil {
		return
	}
	if mp == nil || mp.Discovered.Manifest == nil || mp.State == plugin.StateFailed {
		_ = reg.ReplaceNamespace("worker-manifest", nil)
		return
	}
	component := mp.Discovered.Manifest.Components.Get("daemon")
	if component == nil || !component.Enabled {
		_ = reg.ReplaceNamespace("worker-manifest", nil)
		return
	}
	var contributions []capability.Capability
	for _, decl := range component.Capabilities {
		if decl.Name == "" {
			slog.Warn("skipping plugin capability with empty name", "plugin", mp.Discovered.Manifest.Name, "component", "daemon")
			continue
		}
		trust, ok := workerCapabilityTrust(decl.Trust)
		if !ok {
			slog.Warn("skipping plugin capability with unknown trust",
				"plugin", mp.Discovered.Manifest.Name,
				"component", "daemon",
				"capability", decl.Name,
				"trust", decl.Trust)
			continue
		}
		contributions = append(contributions, capability.Capability{
			Name: decl.Name, Composable: decl.Composable,
			Component: "daemon", DiscoverySource: mp.Discovered.Source, SourceRank: plugin.PluginSourceRank(mp.Discovered.Source),
			Category: decl.Category,
			Trust:    trust,
			Source:   mp.Discovered.Manifest.Name,
			Label:    decl.Label,
		})
	}
	if err := reg.ReplaceNamespace("worker-manifest", contributions); err != nil {
		slog.Error("capability snapshot refused", "error", err)
	}
}

func workerCapabilityTrust(value string) (capability.Trust, bool) {
	switch value {
	case "local":
		return capability.TrustLocal, true
	case "cloud":
		return capability.TrustCloud, true
	default:
		return 0, false
	}
}

func daemonManifestHasRemoteWorkerCapability(manifest *plugin.Manifest, _ *capability.Registry) bool {
	if manifest == nil {
		return false
	}
	component := manifest.Components.Get("daemon")
	return component != nil && component.Enabled && remoteWorkerDaemonOperatorDeclared(component.Capabilities)
}

func isRemoteWorkerCapabilityDecl(decl plugin.CapabilityDecl) bool {
	return remoteWorkerDaemonOperatorDeclared([]plugin.CapabilityDecl{decl})
}

func daemonPluginIsTrustedRemoteWorkerProvider(mp *plugin.ManagedPlugin, projectRoot string, _ *capability.Registry) bool {
	if mp == nil || mp.Discovered.Manifest == nil {
		return false
	}
	if !trustedWorkerDaemonOperatorSource(mp.Discovered.Source, mp.Discovered.Dir, mp.Discovered.Manifest.Transport, projectRoot) {
		return false
	}
	component := mp.Discovered.Manifest.Components.Get("daemon")
	if component == nil || !component.Enabled {
		return false
	}
	for _, decl := range component.Capabilities {
		if isRemoteWorkerCapabilityDecl(decl) {
			return true
		}
	}
	return false
}

func pluginDirIsWithinProjectPluginsDir(pluginDir, projectRoot string) bool {
	return workerPluginDirIsWithinProjectPluginsDir(pluginDir, projectRoot)
}

func applyRemoteWorkerCredentialEnv(mp *plugin.ManagedPlugin, root, apiURL string, credential workercred.Credential) error {
	if mp == nil || mp.Discovered.Manifest == nil {
		return fmt.Errorf("remote worker daemon plugin is missing manifest")
	}
	raw, err := marshalRemoteWorkerCredentialEnv(credential)
	if err != nil {
		return fmt.Errorf("encode %s for daemon plugin: %w", workercred.EnvCredentialVariable, err)
	}

	manifestForWorker := *mp.Discovered.Manifest
	manifestForWorker.ConsumesCredentials = false
	pluginEnv := plugin.BuildPluginEnvironment(
		root,
		"",
		"",
		nil,
		workerOperatorCredentialEnvKeys,
		&manifestForWorker,
	)
	pluginEnv.Env["WEFT_WORKSPACE"] = mp.Discovered.Env["WEFT_WORKSPACE"]
	if apiURL != "" {
		pluginEnv.Env["WEFT_API_URL"] = apiURL
	}
	pluginEnv.Env[workercred.EnvCredentialVariable] = string(raw)

	if mp.Discovered.Env == nil {
		mp.Discovered.Env = make(map[string]string)
	}
	for _, key := range workerOperatorCredentialEnvKeys {
		delete(mp.Discovered.Env, key)
	}
	for k, v := range pluginEnv.Env {
		mp.Discovered.Env[k] = v
	}
	mp.Discovered.BlockedEnv = appendUniqueStrings(mp.Discovered.BlockedEnv, pluginEnv.BlockedEnv...)

	if setter, ok := mp.Transport.(plugin.EnvSetter); ok {
		pluginEnv.ApplyToTransport(setter)
	}
	return nil
}

func marshalRemoteWorkerCredentialEnv(credential workercred.Credential) ([]byte, error) {
	wire := struct {
		AccessToken          string `json:"access_token"`
		AccessTokenExpiresIn int64  `json:"access_token_expires_in,omitempty"`
		RefreshToken         string `json:"refresh_token"`
		WorkerID             string `json:"worker_id"`
		ScopeID              string `json:"scope_id,omitempty"`
	}{
		AccessToken:          credential.AccessToken,
		AccessTokenExpiresIn: credentialAccessTokenExpiresIn(credential),
		RefreshToken:         credential.RefreshToken,
		WorkerID:             credential.WorkerID,
		ScopeID:              credential.GetScope(),
	}
	return json.Marshal(wire)
}

func credentialAccessTokenExpiresIn(credential workercred.Credential) int64 {
	if credential.AccessTokenExpiry.IsZero() {
		return 0
	}
	ttl := time.Until(credential.AccessTokenExpiry)
	if ttl <= 0 {
		return 0
	}
	return int64((ttl + time.Second - 1) / time.Second)
}

func workerCredentialBlockedEnvKeys() []string {
	keys := make([]string, 0, 1+len(workerOperatorCredentialEnvKeys))
	keys = append(keys, workercred.EnvCredentialVariable)
	keys = append(keys, workerOperatorCredentialEnvKeys...)
	return keys
}

func applyWorkerCredentialBlockedEnv(mp *plugin.ManagedPlugin) {
	if mp == nil {
		return
	}
	keys := workerCredentialBlockedEnvKeys()
	if mp.Discovered.Env == nil {
		mp.Discovered.Env = make(map[string]string)
	}
	for _, key := range keys {
		delete(mp.Discovered.Env, key)
	}
	mp.Discovered.BlockedEnv = appendUniqueStrings(mp.Discovered.BlockedEnv, keys...)
	if setter, ok := mp.Transport.(plugin.EnvSetter); ok {
		plugin.PluginEnvironment{BlockedEnv: keys}.ApplyToTransport(setter)
	}
}

func appendUniqueStrings(existing []string, values ...string) []string {
	seen := make(map[string]bool, len(existing))
	for _, v := range existing {
		seen[v] = true
	}
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		existing = append(existing, v)
	}
	return existing
}

// activateGatePlugin activates the preferred gate plugin process. No-op when
// no gate plugin is loaded.
func activateGatePlugin(pluginMgr *plugin.PluginManager) {
	mp, found := pluginMgr.PreferredLoadedPluginForComponent("gates")
	if !found {
		return
	}
	if err := pluginMgr.Activate(mp.Discovered.Manifest.Name, []string{"gates"}); err != nil {
		slog.Warn("plugin gate activation failed", "plugin", mp.Discovered.Manifest.Name, "error", err)
	}
}

// buildGateRunner runs registered local gates directly and routes other gates by
// active-owner declaration through review.evaluate or gates.evaluate. Declared
// review names win; unclaimed catalog names use the shared plugin protocol client.
// Undeclared names retain review pass-through when available. Otherwise the typed
// provider_unavailable error follows the binding policy (default: escalate).
func buildGateRunner(pluginMgr *plugin.PluginManager, _ string) executor.GateRunnerIface {
	return runcomposition.GateRunner(workerDaemonRouter(pluginMgr))
}

// observedLaunchMode derives the DEFAULT launch mode from the context this
// process can observe. The defining property of a foreground worker is an
// attached controlling terminal (Ctrl-C stops it); a detached/headless worker
// has none. We proxy that with stdin being a tty, NOT stdout: a foreground
// worker that redirects only its output (`weft worker start >out.log`) still
// has an interactive stdin/Ctrl-C and must stay foreground, whereas a truly
// detached daemon closes/redirects stdin. Keying off stdout would mislabel that
// redirected-output case as headless.
//
// This is a heuristic default, honest only until the sibling worker-start
// wiring (C1) lands; C1 then supplies the authoritative -d/--detach flag value
// through the same workerlabels.SelfHostedRegistrationLabels seam, replacing
// this observation. NormalizeMode guarantees the wire value is always one of
// the two valid modes either way.
func observedLaunchMode() string {
	if isatty.IsTerminal(os.Stdin.Fd()) {
		return workerlabels.ModeForeground
	}
	return workerlabels.ModeHeadless
}

// buildWorkerBackend selects the worker task backend, returning the backend's
// leaser/reporter/lifecycle plus an optional legacy tenant ID.
//
// Selection order:
//  1. Remote worker intent (the daemon:worker-operator cloud-trust capability, or
//     an explicit WEFT_WORKER_CREDENTIAL in the host environment) requires an
//     active daemon plugin that passes daemonPluginIsTrustedRemoteWorkerProvider.
//     The host routes worker_* over stdio/daemon protocol through
//     newPluginWorkerCredentialBackend and passes only the pre-selected
//     per-worker HS256 credential to that plugin.
//  2. A non-cloud daemon provider selects the plain local plugin backend
//     (newPluginWorkerBackend).
//  3. Otherwise there is no backend to build. The host owns no local SQLite task
//     queue, so no daemon provider plus no remote capability is a configuration
//     error rather than a silent in-process fallback.
func buildWorkerBackend(
	ctx context.Context,
	cfg *daemon.Config,
	root, apiURL string,
	hasRemoteWorkerOperator bool,
	identity coreworker.WorkerIdentity,
	pluginMgr *plugin.PluginManager,
	capReg *capability.Registry,
	workerCredential workerCredentialSelection,
	workerCredentialEnvPresent bool,
) (worker.TaskLeaser, executor.TaskSource, worker.WorkerLifecycle, string, error) {
	_ = hasRemoteWorkerOperator
	if err := requireCanonicalWorkerRoot(root); err != nil {
		return nil, nil, nil, "", err
	}
	router := workerDaemonRouter(pluginMgr)
	mode, bindingErr := resolveWorkerDaemonOwner(router, root)
	if bindingErr != nil {
		return nil, nil, nil, "", bindingErr
	}
	remoteWorkerIntent := mode.TrustedRemoteOperator || workerCredentialEnvPresent
	remoteOperatorDeclared := remoteWorkerDaemonOperatorDeclared(router.Binding("daemon").Capabilities)
	if remoteOperatorDeclared && !mode.TrustedRemoteOperator {
		return nil, nil, nil, "", fmt.Errorf(
			"remote worker capability requires an active trusted daemon provider declaring daemon:worker-operator; refusing direct HTTP/local fallback")
	}
	if workerCredentialEnvPresent && !mode.TrustedRemoteOperator &&
		!remoteOperatorDeclared {
		owner := mode.Owner
		if owner == "" {
			owner = "none configured"
		}
		return nil, nil, nil, "", fmt.Errorf("%s is set, which requests a remote worker, but daemon owner %s is a local provider; unset %s to run a local worker, or activate a trusted remote worker provider", workercred.EnvCredentialVariable, owner, workercred.EnvCredentialVariable)
	}

	if pluginMgr != nil {
		if remoteWorkerIntent {
			if router.HasDaemonProvider() && activeDaemonProviderIsTrustedRemoteWorkerProvider(pluginMgr, root, capReg) {
				if workerCredential.source == nil {
					return nil, nil, nil, "", fmt.Errorf("remote worker capability requires selected worker credential before daemon backend construction")
				}
				leaser, reporter, lifecycle := newPluginWorkerCredentialBackend(router, workerCredential.source, workerCredential.credential)
				if workerCredential.credential.WorkerID != "" {
					lifecycle = newPreRegisteredLifecycle(lifecycle, workerCredential.credential.WorkerID)
				}
				slog.Info("worker backend initialized",
					"mode", "plugin-credential",
					"worker_id", workerCredential.credential.WorkerID,
					"credential_source", workerCredential.sourceLabel,
				)
				return leaser, reporter, lifecycle, "", nil
			}
			return nil, nil, nil, "", fmt.Errorf(
				"remote worker capability requires an active trusted daemon provider declaring daemon:worker-operator; refusing direct HTTP/local fallback")
		}
		if router.HasDaemonProvider() {
			leaser, reporter, lifecycle := newPluginWorkerBackend(router)
			slog.Info("worker backend initialized", "mode", "plugin")
			return leaser, reporter, lifecycle, "", nil
		}
	}

	if remoteWorkerIntent {
		return nil, nil, nil, "", fmt.Errorf(
			"remote worker capability requires an active trusted daemon provider declaring daemon:worker-operator; refusing direct HTTP/local fallback")
	}

	return nil, nil, nil, "", fmt.Errorf(
		"no worker task backend available: no active daemon plugin provides the task queue and no remote worker capability is registered")
}

func activeDaemonProviderIsTrustedRemoteWorkerProvider(pluginMgr *plugin.PluginManager, root string, _ *capability.Registry) bool {
	mode, err := resolveWorkerDaemonOwner(workerDaemonRouter(pluginMgr), root)
	return err == nil && mode.TrustedRemoteOperator
}

// preRegisteredHeartbeatInterval is the heartbeat interval the shim
// reports back to WorkerLoop.Run for pre-registered workers. It mirrors
// the remote daemon provider's default heartbeat interval so the daemon ticker
// stays well below the provider's stale threshold.
const preRegisteredHeartbeatInterval = 30 * time.Second

// preRegisteredLifecycle wraps a worker.WorkerLifecycle so that workers
// authenticated by a pre-issued HS256 credential (loaded via
// `weft worker register`) participate in the standard worker loop
// without re-registering with the remote provider.
//
// WorkerLoop.Run() always calls lifecycle.Register() to obtain a
// HeartbeatInterval before starting the heartbeat goroutine. For a
// pre-registered worker the underlying register() call would 4xx (the
// worker already exists in the remote provider), so Register here is a no-op shim that
// returns a synthetic accepted response. Heartbeat() and Close()
// delegate to the real lifecycle so the daemon-side heartbeat goroutine
// hits the live /api/c2/workers/{id}/heartbeat endpoint.
type preRegisteredLifecycle struct {
	inner    worker.WorkerLifecycle
	workerID string
}

func newPreRegisteredLifecycle(inner worker.WorkerLifecycle, workerID string) *preRegisteredLifecycle {
	return &preRegisteredLifecycle{inner: inner, workerID: workerID}
}

// Register suppresses the in-process register call (the worker is
// already registered with the remote provider) and returns a synthetic accepted response
// carrying the remote provider's default heartbeat interval. It also issues one real
// Heartbeat upfront to fail-fast when the credential is unusable —
// without this validation, an expired/revoked credential would
// silently keep the worker in WorkerLoop.Run() until the first ticker
// tick, with the user only seeing failures via lease 401s.
func (l *preRegisteredLifecycle) Register(ctx context.Context, _ coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	if _, err := l.inner.Heartbeat(ctx); err != nil {
		return coreworker.RegisterResponse{}, fmt.Errorf("validate pre-registered worker credential via heartbeat: %w", err)
	}
	return coreworker.RegisterResponse{
		WorkerID:          l.workerID,
		Accepted:          true,
		HeartbeatInterval: preRegisteredHeartbeatInterval,
	}, nil
}

// Heartbeat delegates to the wrapped lifecycle so the daemon-side
// heartbeat goroutine reaches the live remote provider endpoint.
func (l *preRegisteredLifecycle) Heartbeat(ctx context.Context) (coreworker.HeartbeatResponse, error) {
	return l.inner.Heartbeat(ctx)
}

// Close delegates to the wrapped lifecycle to release transport
// resources at shutdown.
func (l *preRegisteredLifecycle) Close() error {
	return l.inner.Close()
}

// Compile-time check.
var _ worker.WorkerLifecycle = (*preRegisteredLifecycle)(nil)

// workerID generates one identity. Worker startup admits its complete name
// inventory before any filesystem effect; collisions are refused, never retried.
func workerID() (string, error) {
	var prefix string
	if workerscope.TestMode() {
		var err error
		prefix, err = workerscope.LocalWorkerPrefix()
		if err != nil {
			return "", err
		}
	} else {
		prefix = "worker-" + workerlabels.Hostname()
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%x", prefix, b[:]), nil
}

// loadDaemonWorkerCredential resolves the worker credential the daemon
// will authenticate to the remote provider with. It implements the agreed precedence:
//
//  1. WEFT_WORKER_CREDENTIAL env var — debug / CI override.
//  2. Keychain (primary) and file (fallback) under the WorkerID
//     recorded by `weft worker register` in the default-pointer file.
//
// The returned Source is a stable handle the caller can re-Load() and
// Save() through (used by refreshFn to rotate credentials in place).
// The sourceLabel is a human-readable string for the structured log.
//
// This function is the single point of contact between the daemon and
// workercred package — keep it that way. Inlining the chain at call
// sites caused a credential-load regression in an earlier fix.
func loadDaemonWorkerCredential() (workercred.Source, string, workercred.Credential, error) {
	// Env override path. Honour the same env var name as the rest of
	// the codebase. We do NOT fall through to keychain on env-decode
	// errors because a malformed override is almost always operator
	// error and silently masking it would be worse than failing fast.
	if os.Getenv(workercred.EnvCredentialVariable) != "" {
		envSrc := workercred.EnvSource{}
		cred, err := envSrc.Load()
		if err != nil {
			return nil, "", workercred.Credential{}, fmt.Errorf("decode %s: %w", workercred.EnvCredentialVariable, err)
		}
		if err := workerscope.RefuseProductionIdentity(cred.WorkerID); err != nil {
			return nil, "", workercred.Credential{}, err
		}
		return envSrc, workercred.EnvCredentialVariable, cred, nil
	}

	// Pointer-driven keychain/file path.
	defaultID, err := workercred.ReadDefaultWorkerID()
	if err != nil {
		return nil, "", workercred.Credential{}, fmt.Errorf("read default worker pointer: %w", err)
	}
	if defaultID == "" {
		return nil, "", workercred.Credential{}, fmt.Errorf("no default worker registered (no %s and no pointer at ~/.weft/workers/%s)",
			workercred.EnvCredentialVariable, workercred.DefaultPointerFileName)
	}
	if err := workerscope.RefuseProductionIdentity(defaultID); err != nil {
		return nil, "", workercred.Credential{}, err
	}
	chain := workercred.NewDefaultLoadChain(defaultID)
	cred, err := chain.Load()
	if err != nil {
		return nil, "", workercred.Credential{}, err
	}
	if err := workerscope.RefuseProductionIdentity(cred.WorkerID); err != nil {
		return nil, "", workercred.Credential{}, err
	}
	return chain, fmt.Sprintf("keychain+file:%s", defaultID), cred, nil
}

// requireCanonicalWorkerRoot refuses a worker project root that is not the
// physical path the project resolver returns. Dispatch records that physical
// root, and the queue matches it as a string, so a logical path (for example
// one reached through a symlinked parent) would bind a worker that can never
// lease the project's tasks.
func requireCanonicalWorkerRoot(root string) error {
	if !filepath.IsAbs(root) {
		return fmt.Errorf("worker project root %q is not an absolute path", root)
	}
	canonical, err := storepaths.NormalizeStorePath(root)
	if err != nil {
		return fmt.Errorf("worker project root %q cannot be resolved: %w", root, err)
	}
	if canonical != filepath.Clean(root) || root != filepath.Clean(root) {
		return fmt.Errorf("worker project root %q is not canonical; use the resolved project root %q", root, canonical)
	}
	return nil
}

func workerCommitIdentityContext(ctx context.Context, root string) (context.Context, error) {
	resolved, err := config.Resolve(root)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", config.CommitIdentityKey, err)
	}
	return cliexec.WithRunCommitIdentity(ctx, resolved.CommitIdentity), nil
}
