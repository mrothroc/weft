// Package weftlocal provides the embedded transport entry point for the
// weft-local plugin. It bridges core's generic tool routing with the
// plugin's domain-specific services by dispatching JSON requests to the
// appropriate service methods based on tool name and action.
package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/plugin/initdiag"
	"wefthq.dev/weft/internal/readverb"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	sharedtasks "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"

	"strings"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// ProtocolError is the structured error carried in a tool response. It is an
// alias for the canonical wire type in core/plugin/transport (source of truth:
// specs/plugin/schemas/protocol_error.json) so the plugin cannot drift into a
// parallel error shape — and so the optional Details map survives the
// pluginserver bridge instead of being rebuilt field-by-field.
type ProtocolError = transport.ProtocolError

// HandlerFunc is the signature for tool action handlers.
type HandlerFunc func(ctx context.Context, params json.RawMessage) (json.RawMessage, error)

type HandlerResult struct {
	value  any
	encode func(any) (json.RawMessage, error)
}

type typedHandler[T any] func(ctx context.Context, params T) (HandlerResult, error)

// requestValidator inspects a decoded request and returns an INVALID_PARAMS
// error for a rule the schema cannot express (a conditional or cross-field
// requirement). Schema-declared required fields are enforced before dispatch,
// not here.
type requestValidator[T any] func(T) error

type requiredField struct {
	name  string
	value string
}

// Plugin is the embedded transport entry point for weft-local.
// It manages the SQLite store, initializes services, and dispatches
// incoming tool requests to the correct service method.
type Plugin struct {
	closeMu           sync.Mutex
	closed            bool
	closeErr          error
	schedulerQueues   []*SDLCQueueProvider
	interchangeFiles  chan struct{}
	runtimeInputs     runtimepath.Inputs
	initTrace         *initdiag.Trace
	store             storage.Store
	services          *services
	handlers          map[string]HandlerFunc // keyed by "toolName.action"
	nativeDecisions   bool                   // Explicit inactive composition; never selected by production startup.
	escStore          escalationStore        // optional root-scoped or injected provider
	ownedEscStore     *escalation.LazyStore  // only the default provider is plugin-owned
	projectRoot       string                 // fixed operator root for project-local capabilities
	reviewRoots       []string               // additive code-review allowlist (see WithReviewRoots)
	exportEnabled     bool                   // whether to write JSON sidecar files
	listPageBudget    int
	absentReadRefusal string
	// enforceClaimAuthorship upgrades the default observe-only claim policy to
	// refusal on a contract mismatch. It is construction-only on purpose: the
	// plugin's fixed config key surface must not grow an accidental seventh key.
	enforceClaimAuthorship bool

	// Init-cached symlink-resolution of the TRUSTED code-review allowlist roots
	// (projectRoot + reviewRoots), computed once in New() by
	// initReviewRootAllowlist. code.review confines caller-supplied paths against
	// these frozen-at-startup canonical forms instead of re-EvalSymlinks-ing the
	// operator config on every request. The UNTRUSTED caller `root`/`code_files`
	// are still resolved fresh per request (see handlers_code.go), so caching the
	// trusted side does not weaken per-request TOCTOU confinement — and freezing
	// the boundary at startup means a symlink repointed at runtime cannot widen
	// the allowlist.
	projectRootResolved   string   // canonical form of trimmed projectRoot; "" when unset or unresolvable
	projectRootResolveErr error    // set when trimmed projectRoot != "" but pathutil.Resolve failed (fail closed, no lexical fallback)
	reviewRootsResolved   []string // canonical forms of the resolvable reviewRoots entries (empty/unresolvable dropped)

	// allowlistGitCommonDirs holds the canonical git-common-dir of each
	// allowlist root (projectRoot + reviewRoots) that is inside a git
	// repository, computed once at construction. A linked git worktree of an
	// allowlisted repo lives OUTSIDE the allowlist tree but shares its
	// git-common-dir, so a candidate root whose git-common-dir is in this set
	// is admitted as "the same repo" without widening the allowlist to
	// arbitrary paths. Empty when no allowlist root is a git repo.
	allowlistGitCommonDirs []string

	// decodeParamTypes records, per "tool.action", the request struct the typed
	// handler decodes into. Populated by registerHandler; read only by the
	// schema-vs-decode-struct guard. See recordDecodeParamType.
	decodeParamTypes map[string]reflect.Type
}

// Option configures a Plugin.
type Option func(*Plugin)

// WithStoreReadRefusal refuses absent reads with the host-decided message.
func WithStoreReadRefusal(message string) Option {
	return func(p *Plugin) { p.absentReadRefusal = message }
}

// WithStore sets a pre-initialized store instead of creating one from a
// database path. Useful for testing with in-memory databases.
func WithStore(store storage.Store) Option {
	return func(p *Plugin) {
		p.store = store
	}
}

// WithNativeDecisionStore composes provider-owned tool reads and writes explicitly.
// Production startup does not select this composition before the ownership cutover.
func WithNativeDecisionStore(store *sqlite.DecisionContextStore) Option {
	return func(p *Plugin) {
		if store != nil {
			p.store = store
			p.escStore = store
			p.nativeDecisions = true
		}
	}
}

// WithEscalationStore overrides the root-scoped default with a borrowed store.
// The caller retains ownership. Nil leaves the root-scoped default available.
func WithEscalationStore(store *escalation.Store) Option {
	return func(p *Plugin) {
		if store == nil {
			p.escStore = nil
		} else {
			p.escStore = store
		}
	}
}

// WithProjectRoot sets the fixed operator root for project-local capabilities,
// including escalation storage and export paths. It also applies with WithStore.
func WithProjectRoot(root string) Option {
	return func(p *Plugin) {
		p.projectRoot = root
	}
}

// WithReviewRoots sets the additive allowlist of directories that
// `code action=review` may anchor its file confinement to when the caller
// supplies a `root` parameter. docs_current also uses this allowlist to admit
// workspaces for generator execution (see DaemonCapabilities.ResolveGateRoot).
// Review reads and documentation generator execution share this trusted scope.
//
// For code review, a supplied `root` is honored only if it equals
// the project root OR is nested under one of these entries (symlink-resolved);
// otherwise it is rejected. This enables reviewing a feature-branch worktree
// that lives OUTSIDE the daemon's frozen-at-startup WEFT_PROJECT_ROOT without
// widening reads to arbitrary filesystem locations. Mirrors the `review_roots`
// allowlist used by the cloud plugin's review-roots enforcement.
//
// When empty (the default), no caller-supplied `root` outside the project root
// is permitted — code review stays confined to WEFT_PROJECT_ROOT exactly as
// before this option existed.
//
// Independently of this list, a caller `root` that is a linked git worktree of
// an allowlisted repo (project root or a review_roots entry) is admitted via its
// shared git-common-dir — so parallel agents working in worktrees do not need
// each worktree path added by hand. Full rule:
// docs/architecture/code-review-root-allowlist.md.
func WithReviewRoots(roots []string) Option {
	return func(p *Plugin) {
		p.reviewRoots = append([]string(nil), roots...)
	}
}

// WithExportEnabled enables or disables the JSON sidecar export feature.
// When true, the SQLite store writes a JSON file alongside the database for
// each created/updated/deleted entity. Ignored when WithStore is used.
func WithExportEnabled(enabled bool) Option {
	return func(p *Plugin) {
		p.exportEnabled = enabled
	}
}

// WithClaimAuthorshipEnforcement opts local task claims into refusing a design
// authorship mismatch. The default evaluates and logs every classification but
// admits verdict mismatches because daemon workers claim under worker identity;
// operators must opt in only when their scheduler preserves author identity.
func WithClaimAuthorshipEnforcement() Option {
	return func(p *Plugin) {
		p.enforceClaimAuthorship = true
	}
}

// ClaimAuthorshipEnforced reports whether this plugin instance refuses a
// mismatched claim (true) or classifies and admits it (false, the default).
//
// Exported so the ENTRY POINT'S WIRING is testable. That matters more than it
// looks: ADR 0001's enforcement shipped INERT precisely because the option
// existed, was correct, and had no production caller — a state no test could
// observe from outside the package. A construction-path assertion is what turns
// "the switch is wired" from a claim into a check.
func (p *Plugin) ClaimAuthorshipEnforced() bool {
	if p == nil {
		return false
	}
	return p.enforceClaimAuthorship
}

// New creates a new Plugin. If no WithStore option is provided, a lazy SQLite
// store is wired for dbPath: the underlying database is NOT opened or migrated
// until the first storage operation. This keeps plugin construction (and the
// stdio handshake) side-effect-free, so a process booted only for the always-on
// gates/patterns components (e.g. in cloud mode, where weft-local is not the
// storage backend) never touches — and never crashes on — a foreign or
// incompatible local .weft/sdlc.db. See lazy_store.go for the rationale.
// WithInitTrace enables optional startup markers; ordinary library use is quiet.
func WithInitTrace(trace *initdiag.Trace) Option { return func(p *Plugin) { p.initTrace = trace } }

func New(dbPath string, opts ...Option) (*Plugin, error) {
	p := &Plugin{
		handlers:         make(map[string]HandlerFunc),
		interchangeFiles: make(chan struct{}, 1),
		listPageBudget:   DefaultListPageBudget,
	}
	for _, o := range opts {
		o(p)
	}

	if err := p.validateNativeDecisionComposition(); err != nil {
		return nil, err
	}

	done := p.initTrace.Begin("plugin.escalation_provider")
	p.initEscalationStore()
	done()

	// Resolve the trusted code-review allowlist roots ONCE, now that all options
	// are applied. code.review confines against these cached canonical forms
	// rather than re-resolving the operator config on every request.
	p.initReviewRootAllowlist()

	// Wire a lazy store if one was not provided. The lazy proxy opens the
	// SQLite database on first use, not at construction, so the handshake and
	// component registration below stay store-free.
	done = p.initTrace.Begin("plugin.lazy_store")
	if p.store == nil {
		lazy := newLazyStore(dbPath, p.projectRoot, p.exportEnabled)
		lazy.absentReadRefusal = p.absentReadRefusal
		p.store = lazy
	}

	done()
	done = p.initTrace.Begin("plugin.services")
	// Bind the operator root once for all store-derived services, including
	// daemon and entity constructions that do not pass TaskService options.
	if rooted, ok := p.store.(interface{ SetWorkflowProjectRoot(string) }); ok {
		rooted.SetWorkflowProjectRoot(p.projectRoot)
	}
	// Initialize services.
	p.services = buildServices(p.store, p.projectRoot, p.enforceClaimAuthorship)

	done()
	done = p.initTrace.Begin("plugin.handlers")
	// Register handlers for all tools.
	registerAllHandlers(p)
	done()

	return p, nil
}

// initReviewRootAllowlist symlink-resolves the trusted code-review allowlist
// roots (projectRoot + reviewRoots) once at construction, caching the canonical
// forms used by code.review's per-request confinement checks. It is fail-closed:
// pathutil.Resolve never returns a lexical fallback, so an unresolvable root is
// recorded as an error (projectRoot) or dropped (reviewRoots) rather than cached
// as an unverified path. An empty projectRoot is left unresolved — filepath.Abs
// of "" is the process cwd, which must never become the review root.
func (p *Plugin) initReviewRootAllowlist() {
	done := p.initTrace.Begin("plugin.root_resolution")
	if root := strings.TrimSpace(p.projectRoot); root != "" {
		resolved, err := pathutil.Resolve(root)
		if err != nil {
			p.projectRootResolveErr = err
		} else {
			p.projectRootResolved = resolved
		}
	}
	for _, r := range p.reviewRoots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		resolved, err := pathutil.Resolve(r)
		if err != nil {
			// An unresolvable configured review root simply does not admit any
			// caller root (matches the pre-cache allow() returning false for it).
			continue
		}
		p.reviewRootsResolved = append(p.reviewRootsResolved, resolved)
	}
	done()
	done = p.initTrace.Begin("plugin.git_common_dirs")
	p.initAllowlistGitCommonDirs()
	done()
}

// initAllowlistGitCommonDirs computes and caches the canonical git-common-dir
// of each allowlist root (projectRoot + reviewRoots) that is inside a git
// repository. code.review admits a caller root that is a linked git worktree of
// an allowlisted repo by matching the candidate's git-common-dir against this
// set (see reviewRootResolvedIfAllowed). Roots that are not git repositories
// contribute nothing — they have no worktrees to admit — so the set stays a
// tight "same-repo" boundary rather than a path prefix. Fail-closed: a git
// lookup failure simply omits that root.
func (p *Plugin) initAllowlistGitCommonDirs() {
	roots := make([]string, 0, 1+len(p.reviewRootsResolved))
	if p.projectRootResolved != "" {
		roots = append(roots, p.projectRootResolved)
	}
	roots = append(roots, p.reviewRootsResolved...)

	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), gitCommonDirLookupTimeout)
	defer cancel()
	seen := make(map[string]bool)
	for _, r := range roots {
		if ctx.Err() != nil {
			warnGitCommonDir(ctx.Err(), r, started, "shared_batch")
			break
		}
		commonDir, err := gitCommonDirWithContext(ctx, r)
		if err != nil {
			warnGitCommonDir(err, r, started, "shared_batch")
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if seen[commonDir] {
			continue
		}
		seen[commonDir] = true
		p.allowlistGitCommonDirs = append(p.allowlistGitCommonDirs, commonDir)
	}
}

// NewSchedulerQueueProvider binds a scheduler reaper to the lifetime of the
// shared store. Construction does not open the store.
func (p *Plugin) NewSchedulerQueueProvider(claimer Claimer, agentID string, leaseTTL, reapInterval time.Duration, options ...func(*SDLCQueueProvider)) (*SDLCQueueProvider, error) {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if p.closed {
		return nil, errors.New("scheduler queue provider: plugin closed")
	}
	queue := NewSDLCQueueProvider(context.Background(), p.store, claimer, agentID, leaseTTL, reapInterval, options...)
	p.schedulerQueues = append(p.schedulerQueues, queue)
	return queue, nil
}

// Close joins scheduler reapers before closing both owned stores. Injected
// escalation stores remain borrowed.
func (p *Plugin) Close() error {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if p.closed {
		return p.closeErr
	}
	p.closed = true
	for _, queue := range p.schedulerQueues {
		queue.Stop()
	}
	p.schedulerQueues = nil
	p.closeErr = p.store.Close()
	if p.ownedEscStore != nil {
		p.closeErr = errors.Join(p.closeErr, p.ownedEscStore.Close())
	}
	return p.closeErr
}

// Store returns the underlying storage.Store. Used by pluginserver to wire the
// storage component handlers for the stdio subprocess boot path.
func (p *Plugin) Store() storage.Store {
	return p.store
}

// SetReleaseTransitionGate installs the shared release-lifecycle gate used by
// the in-process release service.
func (p *Plugin) SetReleaseTransitionGate(gate service.ReleaseTransitionGate) {
	p.services.entity.Releases.SetTransitionGate(gate)
}

// SetReleaseDeferralUpdate installs the shared local deploy-and-audit transaction.
func (p *Plugin) SetReleaseDeferralUpdate(update service.ReleaseDeferralUpdate) {
	p.services.entity.Releases.SetDeferralUpdate(update)
}

// The former public SQLDB() (*sql.DB, error) and ProjectRoot() string methods
// were removed in the storage-containment work: they leaked a raw database
// handle and the project root across the plugin's public boundary. The
// pluginserver daemon bridges now consume behavior factories via
// DaemonCapabilities (see daemoncap.go), which resolve the *sql.DB internally
// through the unexported sqliteDB() resolver — preserving the single-opener
// invariant without exposing storage internals.

// HandleRequest dispatches a tool request to the correct handler based on
// toolName and the "action" field in params.
func (p *Plugin) HandleRequest(ctx context.Context, toolName string, params json.RawMessage) (json.RawMessage, error) {
	var envelope struct {
		Action string `json:"action"`
	}
	if err := jsonstrict.Project(params, &envelope, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("failed to parse request: %v", err), Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": err.(*jsonstrict.Error).Rule}}
	}
	if envelope.Action == "" {
		return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: action"}
	}

	// Required-parameter enforcement is derived from the embedded derived schema
	// (schemas/<tool>.json) and runs here — before handler lookup, decode, any
	// precondition, any scope gate and any store access. A check inside a handler
	// runs too late: an absent id then reaches a store filter, where "" means
	// "no filter" and returns an unscoped list-all instead of a refusal.
	if err := p.refuseMissingRequiredFields(toolName, envelope.Action, params); err != nil {
		return nil, err
	}

	key := toolName + "." + envelope.Action
	fn, ok := p.handlers[key]
	if !ok {
		return nil, &ProtocolError{
			Code:    "NOT_FOUND",
			Message: fmt.Sprintf("no handler for %s action=%s", toolName, envelope.Action),
		}
	}

	if readverb.IsRead(envelope.Action) || key == "projects.report_unassigned" || key == "knowledge.history" {
		ctx = storeinit.WithReadSnapshot(ctx)
	} else if envelope.Action == "create" || envelope.Action == "update" || envelope.Action == "delete" {
		ctx = storeinit.WithStoreMutation(ctx)
	} else {
		ctx = storeinit.WithWriteAccess(ctx)
	}
	return fn(ctx, params)
}

// RegisterHandler registers a handler for a specific tool/action pair.
// This is exported for use by the embedded transport registration.
func (p *Plugin) RegisterHandler(toolName, action string, fn HandlerFunc) {
	p.handlers[toolName+"."+action] = fn
}

// recordDecodeParamType records the concrete request struct a typed handler
// decodes into, keyed "tool.action".
//
// Six advertised design section parameters once had no
// fields on the decode struct, so encoding/json discarded them silently and the
// mismatch stayed invisible until a caller tried it. registerHandler is the
// only place that knows T, and it erases T into a closure — so without this
// record there is nothing for a guard to compare the shipped schema against.
//
// This is one map write per handler at registration; nothing reads it on a
// request path.
func (p *Plugin) recordDecodeParamType(toolName, action string, t reflect.Type) {
	if p.decodeParamTypes == nil {
		p.decodeParamTypes = make(map[string]reflect.Type)
	}
	p.decodeParamTypes[toolName+"."+action] = t
}

// DecodeParamTypes exposes the recorded request struct types so the
// schema-vs-decode-struct guard can check what the shipped schema advertises
// against what the handler can actually receive. The returned map is the live
// one; callers must not mutate it.
func (p *Plugin) DecodeParamTypes() map[string]reflect.Type { return p.decodeParamTypes }

// registerHandler wires one action into the plugin's dispatch table.
//
// Schema-declared required parameters are enforced once, in HandleRequest,
// before dispatch (see refuseMissingRequiredFields). Validators passed here are
// reserved for rules the schema cannot express — a genuinely conditional or
// cross-field requirement — and must not duplicate a required field.
func registerHandler[T any](p *Plugin, toolName, action, entity string, fn typedHandler[T], validators ...requestValidator[T]) {
	p.recordDecodeParamType(toolName, action, reflect.TypeFor[T]())
	p.RegisterHandler(toolName, action, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if err := paramcontract.RefuseUnknown(toolName+"."+action, raw); err != nil {
			return nil, invalidParams("%v", err)
		}
		var req T
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, invalidParams("parse request: %v", err)
		}
		for _, validate := range validators {
			if err := validate(req); err != nil {
				return nil, err
			}
		}
		resp, err := fn(ctx, req)
		if err != nil {
			return nil, protocolizeError(err, entity)
		}
		encode := resp.encode
		if encode == nil {
			encode = marshalResult
		}
		encoded, err := encode(resp.value)
		if err != nil {
			return nil, err
		}
		if createShapedActions[action] {
			encoded = labelCreatedID(encoded)
		}
		return encoded, nil
	})
}

// createShapedActions is the set of actions that bring a new entity into
// existence and therefore get created_id labeling. "create" is the common
// verb; "store" (designs), "decide" and "relate" (knowledge) create
// entities under other names. labelCreatedID is a no-op for responses
// without an own string `id`, so listing an action here is safe even when
// some of its responses carry no id.
var createShapedActions = map[string]bool{
	"create": true,
	"store":  true,
	"decide": true,
	"relate": true,
}

// labelCreatedID is the shared create-response labeling machinery: for a
// create-shaped action whose response marshals to a JSON object carrying a
// non-empty own `id`, it copies that value into a documented top-level
// `created_id` key so a caller can unambiguously read "the id of the entity
// just created" without confusing it with a sibling parent id
// (e.g. journeys create returns both `id` and `epic_id`). It is purely
// additive — the existing `id` and parent keys are left untouched — and a
// no-op when the response is not a JSON object, has no string `id`, or
// already declares `created_id`. Applied at the single dispatch chokepoint
// so every create-shaped action is covered uniformly.
func labelCreatedID(raw json.RawMessage) json.RawMessage {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	if _, exists := obj["created_id"]; exists {
		return raw
	}
	idRaw, ok := obj["id"]
	if !ok {
		return raw
	}
	var id string
	if err := json.Unmarshal(idRaw, &id); err != nil || id == "" {
		return raw
	}
	obj["created_id"] = idRaw
	relabeled, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return relabeled
}

// HandleComponentRequest dispatches a protocol component request. weft-local
// only implements the daemon component today; tools still route through
// HandleRequest.
func (p *Plugin) HandleComponentRequest(ctx context.Context, component, method string, params json.RawMessage) (json.RawMessage, error) {
	key := component + "." + method
	fn, ok := p.handlers[key]
	if !ok {
		return nil, &ProtocolError{
			Code:    "NOT_FOUND",
			Message: fmt.Sprintf("no handler for component=%s method=%s", component, method),
		}
	}
	return fn(ctx, params)
}

// mapError converts domain errors to ProtocolErrors.
func mapError(err error, entity string) error {
	if err == nil {
		return nil
	}
	if legacy := storeinit.LegacyStoreProtocolError(err); legacy != nil {
		return legacy
	}
	var selection *storepaths.ExpectedStoreRefusal
	if errors.As(err, &selection) {
		return &ProtocolError{Code: "STORE_READ_REFUSED", Message: selection.Error()}
	}
	var addition *taskpolicy.ReleaseAdditionError
	if errors.As(err, &addition) {
		code := "INVALID_PARAMS"
		if addition.Kind == taskpolicy.ReleaseAdditionUnavailable {
			code = "UNAVAILABLE"
		}
		details := map[string]any{"error_kind": addition.Kind}
		if addition.ReleaseID != "" {
			details["release_id"] = addition.ReleaseID
		}
		return &ProtocolError{Code: code, Message: addition.Error(), Details: details}
	}
	var halfPair *taskaudit.IncompleteApprovalPairError
	if errors.As(err, &halfPair) {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: halfPair.Error() + " for a release claim waiver", Details: map[string]any{"error_kind": "incomplete_claim_waiver"}}
	}
	var releaseCheck *taskpolicy.ReleaseCheckRequiredError
	if errors.As(err, &releaseCheck) {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: releaseCheck.Error(), Details: map[string]any{"error_kind": "release_check_required"}}
	}
	var releaseState *taskpolicy.ReleaseStateMismatch
	if errors.As(err, &releaseState) {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: releaseState.Error(), Details: map[string]any{"error_kind": "release_not_in_progress"}}
	}
	var historical *taskpolicy.HistoricalCompletionRequiredError
	if errors.As(err, &historical) {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: historical.Error(), Details: map[string]any{"error_kind": "historical_completion_required"}}
	}
	var completion *sharedtasks.CompletionRefusalError
	if errors.As(err, &completion) {
		details := map[string]any{"error_kind": "completion_refused", "reason": completion.Reason, "task_id": completion.TaskID, "current_status": completion.CurrentStatus, "process_name": completion.ProcessName, "candidates": completion.Candidates, "legal_entry_states": completion.LegalEntryStates}
		if completion.RequestedTarget != "" {
			details["requested_target"] = completion.RequestedTarget
		}
		return &ProtocolError{Code: "INVALID_PARAMS", Message: completion.Error(), Details: details}
	}
	var strict *jsonstrict.Error
	if errors.As(err, &strict) {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: strict.Error(), Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": strict.Rule}}
	}

	// An incompatible/foreign local database is surfaced verbatim with a
	// dedicated code so the operator sees the clear, actionable move-aside /
	// reimport guidance (naming the DB file) instead of a generic
	// "internal error" — and never the raw SQLite column error underneath.
	var backup *sqlite.MigrationBackupError
	if errors.As(err, &backup) {
		return &ProtocolError{Code: "INTERNAL", Message: backup.Error(), Details: map[string]any{"error_kind": "migration_backup_failed"}}
	}
	var incompatDB *sqlite.IncompatibleDatabaseError
	if errors.As(err, &incompatDB) {
		return &ProtocolError{Code: "INCOMPATIBLE_DATABASE", Message: incompatDB.Error()}
	}
	// A schema-version mismatch carries the same class of actionable, operator-
	// facing guidance ("delete the local database to recreate"); surface it with
	// the same dedicated code rather than swallowing it as a generic INTERNAL.
	var schemaMismatch *sqlite.SchemaVersionMismatchError
	if errors.As(err, &schemaMismatch) {
		return &ProtocolError{Code: "INCOMPATIBLE_DATABASE", Message: schemaMismatch.Error()}
	}
	var timestamp *sqlite.TimestampParseError
	if errors.As(err, &timestamp) {
		return &ProtocolError{Code: "INTERNAL", Message: timestamp.Error()}
	}
	if errors.Is(err, model.ErrNotFound) {
		return &ProtocolError{Code: "NOT_FOUND", Message: fmt.Sprintf("%s not found", entity)}
	}
	if errors.Is(err, model.ErrConflict) {
		return &ProtocolError{Code: "CONFLICT", Message: fmt.Sprintf("%s conflict: %v", entity, err)}
	}
	if errors.Is(err, model.ErrInvalid) {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("%s invalid: %v", entity, err)}
	}
	if errors.Is(err, model.ErrForbidden) {
		return &ProtocolError{Code: "FORBIDDEN", Message: fmt.Sprintf("%s forbidden: %v", entity, err)}
	}
	if sqlite.IsRetryableBusy(err) {
		return &ProtocolError{Code: transport.ProtocolCodeConflict, Message: "The store was busy. You may retry the request."}
	}
	return &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("internal error processing %s", entity)}
}

func protocolizeError(err error, entity string) error {
	var protocolErr *ProtocolError
	if errors.As(err, &protocolErr) {
		return err
	}
	if busy := InboxBusyProtocol(err); busy != nil {
		return busy
	}
	return mapError(err, entity)
}

func invalidParams(format string, args ...any) error {
	return &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf(format, args...)}
}

func field(name, value string) requiredField {
	return requiredField{name: name, value: value}
}

// coalesceID resolves an entity id from the canonical entity-qualified
// field (e.g. task_id) falling back to the legacy bare `id` field. The
// entity-qualified value wins when both are supplied. This backs the CLI
// id-flag convention (canonical `<entity>_id` + `--id` alias) while keeping
// legacy `{action, id}` wire payloads working.
func coalesceID(primary, legacy string) string {
	if primary != "" {
		return primary
	}
	return legacy
}

// coalesceConsistentID resolves the canonical entity-qualified id and its
// legacy bare `id` alias, refusing a request that supplies both with different
// values. coalesceID is the canonical-wins rule for read paths and legacy wire
// payloads; this variant is for actions where the two spellings are alternative
// names for the SAME parameter, so a disagreement is a caller bug worth
// surfacing instead of silently picking one. Blankness is judged through
// isBlank, matching the required-field rule, so a whitespace-only alias does
// not count as supplied.
//
// primaryName is the canonical schema property name for the refusal message
// (e.g. "design_id").
func coalesceConsistentID(primaryName, primary, legacy string) (string, error) {
	if !isBlank(primary) && !isBlank(legacy) && primary != legacy {
		return "", invalidParams("conflicting values for %s and id: %q and %q", primaryName, primary, legacy)
	}
	return coalesceID(primary, legacy), nil
}

// isBlank applies the same whitespace rule as typed service admission.
func isBlank(s string) bool {
	return paramcontract.IsBlank(s)
}

// requireFields reports the first required field whose value is blank.
//
// Schema-required fields are enforced once at dispatch (see
// refuseMissingRequiredFields in required_fields.go). requireFields is for the
// rules the flat schema `required` list cannot express — conditional and
// cross-field guards such as "one of id, task_id, or session_id". Both paths
// judge blankness through isBlank, so they agree on what blank means: a
// whitespace-only value is missing, not a store filter.
//
// Callers pass the COALESCED value (coalesceID(canonical, legacy)) so an alias
// like a legacy bare `id` still satisfies the requirement, and name the
// canonical field so the refusal is legible.
func requireFields(fields ...requiredField) error {
	for _, f := range fields {
		if isBlank(f.value) {
			return invalidParams("missing required field: %s", f.name)
		}
	}
	return nil
}
