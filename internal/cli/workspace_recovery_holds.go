package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type workspaceRecoveryHold struct {
	daemonproto.WorkspaceRecoveryHold
	InventoryStatus string `json:"inventory_status"`
	InventoryReason string `json:"inventory_reason,omitempty"`
	WorkspaceID     string `json:"workspace_id,omitempty"`
}

type workspaceInventoryGap struct {
	RuntimeLocator string `json:"runtime_locator,omitempty"`
	Reason         string `json:"reason"`
}

const workspaceHoldInspectionTimeoutDetail = "inspection timed out"

var errWorkspaceHoldInspectionOpen = errors.New("open provider hold inspection")

var readWorkspaceRecoveryHolds = func(ctx context.Context, source string, inputs runtimepath.Inputs) (_ *daemonproto.WorkspaceRecoveryHolds, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer slog.SetDefault(previous)
	session, err := plugin.OpenWorkspaceRecoveryInspection(ctx, source, inputs, func(source string, cfg *config.Config, inventory []plugin.DiscoveredPlugin) coreplugin.ConfigSnapshot {
		return authconfig.BuildPluginConfigSnapshot(source, "", cfg, inventory)
	})
	if err != nil {
		return nil, errors.Join(errWorkspaceHoldInspectionOpen, err)
	}
	if session == nil {
		return nil, ctx.Err()
	}
	defer func() { err = errors.Join(err, session.Close(), ctx.Err()) }()
	result, err := session.WorkspaceRecoveryHolds(ctx)
	return &result, err
}

type workspaceHoldScan struct {
	State           string
	Detail          string
	Rows            []workspaceRecoveryHold
	RestartRequired error
}

func failedWorkspaceHoldScan(ctx context.Context, detail string, cause error) workspaceHoldScan {
	slog.DebugContext(ctx, "workspace recovery hold scan failed", "error", cause)
	scan := workspaceHoldScan{State: "unavailable", Detail: detail, Rows: []workspaceRecoveryHold{}}
	var changed *plugin.DaemonBindingsChangedError
	if errors.As(cause, &changed) {
		// Preserve the restart remedy without returning private errors joined
		// during provider shutdown.
		scan.RestartRequired = changed
	}
	return scan
}

func scanWorkspaceRecoveryHolds(ctx context.Context, source string, inputs runtimepath.Inputs) workspaceHoldScan {
	rows := []workspaceRecoveryHold{}
	result, err := readWorkspaceRecoveryHolds(ctx, source, inputs)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
			errors.Is(err, plugin.ErrHandshakeTimeout) {
			return failedWorkspaceHoldScan(ctx, workspaceHoldInspectionTimeoutDetail, err)
		}
		if errors.Is(err, errWorkspaceHoldInspectionOpen) {
			return failedWorkspaceHoldScan(ctx, "could not open read-only inspection for the selected provider", err)
		}
		return failedWorkspaceHoldScan(ctx, "could not read the selected provider's held executions", err)
	}
	if result == nil {
		return workspaceHoldScan{State: "no_authority", Rows: rows}
	}
	for _, hold := range result.Holds {
		rows = append(rows, workspaceRecoveryHold{WorkspaceRecoveryHold: hold, InventoryStatus: "unresolved"})
	}
	return workspaceHoldScan{State: "complete", Rows: rows}
}

func recoveryInventoryOrigins(ctx context.Context, holds []workspaceRecoveryHold, current string) []string {
	var origins []string
	if current != "" {
		origins = append(origins, current)
	}
	if len(holds) == 0 {
		return origins
	}
	host, err := procidentity.ProcessHostIdentity(ctx)
	seen := map[string]bool{current: true}
	for i := range holds {
		hold := &holds[i]
		switch {
		case hold.LeaseFingerprint == "":
			// Only a fingerprinted hold can establish another inventory origin.
			hold.InventoryReason = "unmatched_without_lease_fingerprint"
		case hold.SourceRoot == "":
			hold.InventoryReason = "source_origin_unverified"
		case err != nil || hold.Host == nil || host.ScopeID == "" || host.DerivationVersion != hold.Host.DerivationVersion:
			hold.InventoryReason = "runtime_origin_unverified"
		case host.ScopeID != hold.Host.ScopeID:
			hold.InventoryReason = "runtime_origin_mismatch"
		case !filepath.IsAbs(hold.RuntimeLocator):
			hold.InventoryReason = "runtime_locator_missing"
		default:
			hold.InventoryReason = "record_unavailable"
			if !seen[hold.RuntimeLocator] {
				origins = append(origins, hold.RuntimeLocator)
				seen[hold.RuntimeLocator] = true
			}
		}
	}
	return origins
}
