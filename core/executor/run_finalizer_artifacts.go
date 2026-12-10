package executor

import (
	"context"
	"errors"
	"path/filepath"
)

// SetArtifactRecovery replaces only the current attempt's observation. It grants
// no effect authority; the finalizer decides whether a failed outcome holds it.
func (f *RunFinalizer) SetArtifactRecovery(r *ArtifactRecovery) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.preparation != nil || f.done != nil {
		return errors.New("artifact recovery after finalization")
	}
	if r != nil {
		if _, err := r.encoded(); err != nil {
			return err
		}
		copy := *r
		copy.Outputs = append([]ArtifactRecoveryOutput(nil), r.Outputs...)
		copy.RecordDigest = ""
		copy.ListCommand = nil
		copy.ReclaimCommand = nil
		r = &copy
	}
	f.artifactRecovery = r
	return nil
}

func (f *RunFinalizer) retainArtifacts(ctx context.Context, p TerminalPayload) (TerminalPayload, error) {
	f.mu.Lock()
	r, ws := f.artifactRecovery, f.workspace
	f.mu.Unlock()
	if r == nil || p.Kind == TerminalReportComplete {
		return p, nil
	}
	if err := f.config.Recovery.Hold(ctx, f.config.Provisioner, ws); err != nil {
		return p, err
	}
	copy := *r
	if ws != nil && ws.ManagedIdentity != nil {
		record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
		if err != nil {
			return p, &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: err}
		}
		ref, ok := record.LeaseReference()
		if !ok || ref != ProvisionOptsFromLease(f.config.Lease).Lease || record.WorkspaceID != ws.ID || record.RunID != copy.RunID || record.RootDir != ws.RootDir {
			return p, &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: errors.New("artifact recovery workspace changed")}
		}
		copy.commands(*record)
	}
	if p.Kind == TerminalReportFail {
		reason, err := AppendArtifactRecovery(p.Reason, &copy)
		if err != nil {
			return p, err
		}
		p.Reason = reason
	} else {
		raw, err := copy.encoded()
		if err != nil {
			return p, err
		}
		metadata := make(map[string]string, len(p.Event.Metadata)+1)
		for k, v := range p.Event.Metadata {
			metadata[k] = v
		}
		metadata["artifact_recovery"] = string(raw)
		p.Event.Metadata = metadata
	}
	return p, nil
}

// ValidateArtifactRecoveryTemplate reserves the full command/digest envelope
// before the engine can write files. No path is truncated to fit a report.
func ValidateArtifactRecoveryTemplate(r ArtifactRecovery, ws *Workspace) error {
	if ws != nil && ws.ManagedIdentity != nil {
		record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
		if err != nil {
			return err
		}
		r.commands(*record)
	}
	_, err := r.encoded()
	return err
}
