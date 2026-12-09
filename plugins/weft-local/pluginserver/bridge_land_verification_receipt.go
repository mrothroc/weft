package pluginserver

import (
	"context"
	"encoding/json"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/verification"
)

func (l landVerification) verifyReceipt(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	req, err := wire.DecodeLandVerificationReceiptRequest(raw)
	if err != nil {
		return nil, err
	}
	if req.TargetOID == "" {
		return nil, wire.Error(transport.ProtocolCodeInvalid, "landing receipt requires a pinned target OID")
	}
	_, operator := localOperatorPrincipal()
	root, err := filepath.EvalSymlinks(l.plugin.DaemonCapabilities().ProjectRoot())
	if !operator || err != nil || root != req.Scope.Project {
		return nil, wire.Error(transport.ProtocolCodeUnauthorized, "landing receipt verification requires the project operator")
	}
	repo, err := executor.WorktreeCommonDirectory(ctx, root)
	if err != nil || repo != req.Source.Repository {
		return nil, wire.Error(transport.ProtocolCodeInvalid, "landing receipt must name the project's Git common directory")
	}
	ref := executor.WorkspaceResultRef{
		RepositoryCommonDir: repo, Branch: req.Source.Ref, BaseCommit: req.Source.BaseOID, HeadCommit: req.Source.HeadOID,
	}
	var evidence json.RawMessage
	for _, result := range req.Evidence {
		if result.Gate == gatecatalog.Verification {
			evidence = result.Payload
		}
	}
	if err = verification.CheckLandReceipt(ctx, ref, req.TargetOID, evidence); err != nil {
		return json.Marshal(wire.LandVerificationReceiptDecision{Detail: err.Error()})
	}
	return json.Marshal(wire.LandVerificationReceiptDecision{Accepted: true})
}
