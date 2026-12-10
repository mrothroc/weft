package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// trackingTmpdirProvisioner wraps the tmpdir provisioner so every workspace it
// creates is removed during t.Cleanup. Production deliberately retains a
// rejected, escalated or crashed workspace for operator recovery; a test that
// keeps its TMPDIR private may discard its own leftovers once the worker has
// stopped. Cleanup removes only a directory directly under the TMPDIR captured
// at provision time whose base name carries the workspace prefix, so it can
// never touch a directory the test did not create.
func trackingTmpdirProvisioner(t *testing.T) executor.Provisioner {
	t.Helper()
	return &trackingTmpdirProvisionerImpl{inner: executor.NewTmpdirProvisioner(), t: t}
}

type trackingTmpdirProvisionerImpl struct {
	inner executor.Provisioner
	t     *testing.T
}

func (p *trackingTmpdirProvisionerImpl) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.inner.Provision(ctx, opts)
	if err != nil || ws == nil {
		return ws, err
	}
	// The built-in allocation directory holds the checkout and its marker, so
	// the directory to discard is the checkout's parent.
	dir := ws.RootDir
	if ws.IsBuiltinTmpdirAllocation() {
		dir = filepath.Dir(dir)
	}
	parent := os.TempDir()
	p.t.Cleanup(func() {
		if isTrackingWorkspaceDir(dir, parent) {
			_ = os.RemoveAll(dir)
		}
	})
	return ws, nil
}

func (p *trackingTmpdirProvisionerImpl) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	return p.inner.Cleanup(ctx, ws)
}

// isTrackingWorkspaceDir reports whether dir is a workspace the tmpdir
// provisioner created in parent: a direct child whose base name carries the
// weft-ws- prefix.
func isTrackingWorkspaceDir(dir, parent string) bool {
	if dir == "" || parent == "" {
		return false
	}
	return filepath.Dir(filepath.Clean(dir)) == filepath.Clean(parent) &&
		strings.HasPrefix(filepath.Base(dir), "weft-ws-")
}
