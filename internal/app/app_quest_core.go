package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/quest"
	"wefthq.dev/weft/internal/storepaths"
)

// coreQuestToolName is the catalog name of the interactive quest tool. It must
// match the weft-local bundle tool name so DedupeActiveBundleToolsByOwnerRank
// resolves the collision (core wins by CoreSourceRank).
const coreQuestToolName = "quest"

// coreQuestComponent is the transport component the core quest tool routes
// through. It uses "tools" so BOTH the MCP path (PluginProxyTool.Handle sends
// method="handle") and the CLI path (pluginproxy.dispatch keeps method="handle"
// for the "tools" component) converge on a single {tool, arguments} envelope —
// one embedded handler serves both surfaces.
const coreQuestComponent = "tools"

// resolveCoreQuestDBPath returns the on-disk path for the core quest store,
// placed in the SAME directory as the effective project DB. Resolution is
// centralized in internal/storepaths (shared with the CLI's dbPath() and the
// daemon store), which honors WEFT_DB before falling back to
// <projectRoot>/.weft. quest.db is a SIBLING of the SDLC/project store, not the
// same file.
//
//   - dbPath set (e.g. WEFT_DB=/tmp/x/test.db)  -> /tmp/x/quest.db
//   - dbPath empty, projectRoot set             -> <projectRoot>/.weft/quest.db
//   - both empty                                -> "" (caller does not register)
//
// Keying off the effective DB directory (not the process cwd) is load-bearing:
// the e2e harness runs each `weft` invocation from a fresh cwd but a stable
// WEFT_DB, so a cwd-derived path would land quest.db in a different directory
// each call and quest state would never persist across invocations. It also
// keeps quest.db (and its WAL sidecars) out of the git worktree when WEFT_DB
// points elsewhere, so the release_shipped git_state gate stays clean.
func resolveCoreQuestDBPath(dbPath, projectRoot string) string {
	return storepaths.ForProjectStore(dbPath, projectRoot).QuestDB()
}

// lazyQuestBackend defers opening the core quest store (which materializes
// quest.db + its WAL sidecars) until the FIRST quest tool call, mirroring the
// weft-local lazyCostBackend pattern (PR #864). An app boot that never touches
// quest therefore writes no quest.db files at all — defense-in-depth for the
// git_state deploy gate — while still resolving the store lazily and caching
// the result (store/handler or open error) under sync.Once.
type lazyQuestBackend struct {
	dbPath string

	once    sync.Once
	handler *quest.Handler
	store   *quest.Store
	err     error
}

// resolve opens the store and builds the service+handler exactly once. A failed
// open is cached and re-returned so a broken backing store fails every call
// consistently rather than retrying on each request.
func (b *lazyQuestBackend) resolve() (*quest.Handler, error) {
	b.once.Do(func() {
		store, err := quest.NewStore(b.dbPath)
		if err != nil {
			b.err = err
			return
		}
		b.store = store
		b.handler = quest.NewHandler(quest.NewService(store))
	})
	return b.handler, b.err
}

// close releases the store if it was ever opened. Safe to call when the backend
// was never resolved (no store opened) — it is then a no-op.
func (b *lazyQuestBackend) close() error {
	if b == nil || b.store == nil {
		return nil
	}
	return b.store.Close()
}

// CoreBundleToolDeclarations returns the host-owned tool catalog for CLI help.
// The declarations need no App, project, store, or transport.
func CoreBundleToolDeclarations() ([]ActiveBundleTool, error) {
	questTool, err := coreQuestToolDeclaration()
	if err != nil {
		return nil, err
	}
	return []ActiveBundleTool{questTool}, nil
}

func coreQuestToolDeclaration() (ActiveBundleTool, error) {
	var schema map[string]any
	if err := json.Unmarshal(quest.SchemaJSON, &schema); err != nil {
		return ActiveBundleTool{}, fmt.Errorf("parsing core quest schema: %w", err)
	}
	return ActiveBundleTool{
		Name:          coreQuestToolName,
		Description:   "Cognitive focus tracking",
		Schema:        mcp.FlattenPluginSchema(schema),
		ActionSchemas: mcp.ActionSchemasByName(schema),
		Component:     coreQuestComponent,
		Timeout:       mcp.DefaultToolTimeout,
		OwnerPlugin:   "core",
		SourceRank:    CoreSourceRank,
	}, nil
}

// buildCoreQuestBundleTool wires the core interactive quest tool. It resolves
// the quest store path BESIDE the effective project DB (honoring WEFT_DB via
// resolveCoreQuestDBPath), defers the store open until first use (lazy), and
// returns an ActiveBundleTool the host injects so `weft quest` and the MCP quest
// tool route to CORE. The returned *lazyQuestBackend must be closed by the
// caller (App.Close). When the resolved path is empty (no project context) it
// returns (zero, nil, nil) — quest is not registered and any lower-precedence
// provider remains.
func buildCoreQuestBundleTool(dbPath, projectRoot string) (ActiveBundleTool, *lazyQuestBackend, error) {
	questDBPath := resolveCoreQuestDBPath(dbPath, projectRoot)
	if questDBPath == "" {
		return ActiveBundleTool{}, nil, nil
	}

	tool, err := coreQuestToolDeclaration()
	if err != nil {
		return ActiveBundleTool{}, nil, err
	}
	backend := &lazyQuestBackend{dbPath: questDBPath}

	transport := plugin.NewEmbeddedTransport()
	// Register the single (component="tools", method="handle") handler that both
	// surfaces target. The envelope is {tool, arguments}; the handler dispatches
	// on arguments.action and maps neutral apperrors sentinels to protocol
	// error codes (mirroring weft-local's mapError). The store is opened on the
	// first call via the lazy backend, not at registration.
	if regErr := transport.RegisterHandler(coreQuestComponent, "handle",
		func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			var inv struct {
				Tool      string          `json:"tool"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(params, &inv); err != nil {
				return nil, &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse quest invocation: %v", err)}
			}
			handler, err := backend.resolve()
			if err != nil {
				return nil, &plugin.ProtocolError{Code: "STORAGE_INIT_FAILED", Message: fmt.Sprintf("core quest store unavailable: %v", err)}
			}
			result, err := handler.Handle(ctx, inv.Arguments)
			if err != nil {
				return nil, questProtocolError(err)
			}
			return result, nil
		}); regErr != nil {
		return ActiveBundleTool{}, nil, fmt.Errorf("registering core quest handler: %w", regErr)
	}

	tool.Transport = transport
	return tool, backend, nil
}

// questProtocolError maps the neutral core/apperrors sentinels a quest handler
// returns to the protocol error codes the CLI/MCP surface expects, mirroring
// plugins/weft-local's mapError so the error surface is identical whichever
// provider serves quest. A ProtocolError passes through unchanged.
func questProtocolError(err error) error {
	var pe *plugin.ProtocolError
	if errors.As(err, &pe) {
		return err
	}
	switch {
	case errors.Is(err, apperrors.ErrNotFound):
		return &plugin.ProtocolError{Code: "NOT_FOUND", Message: err.Error()}
	case errors.Is(err, apperrors.ErrConflict):
		return &plugin.ProtocolError{Code: "CONFLICT", Message: err.Error()}
	case errors.Is(err, apperrors.ErrInvalid):
		return &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	case errors.Is(err, apperrors.ErrForbidden):
		return &plugin.ProtocolError{Code: "FORBIDDEN", Message: err.Error()}
	default:
		return &plugin.ProtocolError{Code: "INTERNAL", Message: err.Error()}
	}
}
