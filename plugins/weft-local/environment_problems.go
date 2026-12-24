package weftlocal

import (
	"context"
	"encoding/json"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// EnvironmentProblems reads the fixed project binding without inbox recovery.
func (p *Plugin) EnvironmentProblems(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	req, err := daemonproto.DecodeEnvironmentProblemsParams(raw)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(p.projectRoot)
	if err != nil || root != req.Root {
		return nil, invalidParams("environment report root mismatch")
	}
	return sqlite.ReadEnvironmentProblems(ctx, p.store, req)
}
