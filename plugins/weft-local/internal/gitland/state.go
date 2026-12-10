package gitland

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type allocationRecord struct {
	Version      int                          `json:"version"`
	Prepare      wire.GitLandPrepareRequest   `json:"prepare"`
	Source       string                       `json:"source"`
	Target       string                       `json:"target"`
	Prepared     *wire.GitLandPrepareResponse `json:"prepared,omitempty"`
	Receipt      *wire.GitLandApplyResponse   `json:"receipt,omitempty"`
	WriteEntered bool                         `json:"write_entered"`
	Released     bool                         `json:"released"`
}

func (r allocationRecord) matches(req wire.GitLandApplyRequest) bool {
	return r.Prepare == req.GitLandPrepareRequest && r.Prepared != nil &&
		r.Prepared.CandidateOID == req.CandidateOID && r.Prepared.CandidateTreeOID == req.VerifiedTreeOID &&
		r.Prepared.WorkspaceHandle == req.WorkspaceHandle
}

type allocation struct {
	operation
	directory, root, handle, refPrefix string
}

func digest(fields ...string) string {
	raw, _ := json.Marshal(fields) // strings have no marshaling error
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (op operation) allocation(id string) allocation {
	handle := digest(op.directory, id)
	dir := filepath.Join(op.directory, handle)
	return allocation{operation: op, directory: dir, root: filepath.Join(dir, "tree"),
		handle: handle, refPrefix: "refs/weft/land/" + handle + "/"}
}

func (a allocation) lock(ctx context.Context, create bool) (func(), error) {
	if create {
		if err := runtimepath.EnsurePrivateDirectory(a.directory); err != nil {
			return nil, refuse(wire.GitLandFailed, "cannot allocate private landing directory")
		}
	} else if info, err := os.Lstat(a.directory); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, refuse(wire.GitLandCandidateChanged, "prepared allocation is missing or inaccessible")
	}
	if physical, err := filepath.EvalSymlinks(a.directory); err != nil || physical != a.directory {
		return nil, refuse(wire.GitLandFailed, "landing allocation identity changed")
	}
	unlock, err := executor.LockWorktreeAllocation(ctx, a.directory)
	if err != nil {
		return nil, refuse(wire.GitLandFailed, "cannot lock the landing allocation")
	}
	return unlock, nil
}

func (a allocation) read() (allocationRecord, error) {
	var record allocationRecord
	raw, err := os.ReadFile(filepath.Join(a.directory, "record.json"))
	if err != nil {
		return record, err
	}
	if err := jsonstrict.Decode(raw, &record); err != nil || record.Version != 1 {
		return record, errors.New("invalid landing allocation record")
	}
	return record, nil
}

func (a allocation) save(record allocationRecord) (err error) {
	file, err := os.CreateTemp(a.directory, ".record-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	err = json.NewEncoder(file).Encode(record)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(a.directory, "record.json")); err != nil {
		return err
	}
	dir, err := os.Open(a.directory)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (a allocation) release(ctx context.Context, record *allocationRecord) error {
	if err := executor.RemoveDetachedWorktree(ctx, a.project, a.root); err != nil {
		return refuse(wire.GitLandCleanupUnconfirmed, "cannot remove the recorded landing worktree")
	}
	for _, name := range []string{"base", "source", "candidate"} {
		if _, err := git(ctx, a.project, "update-ref", "--no-deref", "-d", a.refPrefix+name); err != nil {
			return refuse(wire.GitLandCleanupUnconfirmed, "cannot remove recorded landing refs")
		}
	}
	record.Released = true
	if err := a.save(*record); err != nil {
		return refuse(wire.GitLandCleanupUnconfirmed, "cannot record landing cleanup")
	}
	return nil
}
