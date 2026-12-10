//go:build unix

package adhoclease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func (s *Store) captureDiscardEvidence(ctx context.Context, id string, record executor.WorktreeRecord, ref executor.WorkspaceResultRef) (*discardEvidence, error) {
	capture, err := s.publishDiscardEvidence(ctx, id, record, ref)
	if err != nil {
		return nil, &WorkspaceEvidenceIncomplete{Root: record.RootDir, Err: err}
	}
	return capture, nil
}

func (s *Store) publishDiscardEvidence(ctx context.Context, id string, record executor.WorktreeRecord, ref executor.WorkspaceResultRef) (evidence *discardEvidence, err error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, ErrConflict
	}
	parent := s.layout.WorkspaceRecoveryEvidence()
	dir := filepath.Join(parent, id)
	if err := runtimepath.ValidateDescendant(s.layout, dir); err != nil {
		return nil, err
	}
	for _, path := range []string{parent, dir} {
		if err := runtimepath.EnsurePrivateDirectory(path); err != nil {
			return nil, fmt.Errorf("prepare evidence directory: %w", err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			evidence = nil
			err = errors.Join(err, fmt.Errorf("close evidence directory: %w", closeErr))
		}
	}()
	temp := ".evidence-" + uuid.NewString()
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, fmt.Errorf("create evidence archive: %w", err)
	}
	tempExists := true
	defer func() {
		if tempExists {
			if removeErr := root.Remove(temp); removeErr != nil {
				err = errors.Join(err, fmt.Errorf("remove partial evidence archive: %w", removeErr))
			}
		}
	}()
	sum := sha256.New()
	if err := executor.WriteManagedWorktreeDiscardEvidence(ctx, record, ref, id, io.MultiWriter(file, sum)); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return nil, fmt.Errorf("sync evidence archive: %w", err)
	}
	evidence = &discardEvidence{SHA256: hex.EncodeToString(sum.Sum(nil))}
	if err := root.Link(temp, evidence.SHA256+".zip"); errors.Is(err, os.ErrExist) {
		if err := s.checkExistingDiscardEvidence(id, evidence.SHA256); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, fmt.Errorf("publish evidence archive: %w", err)
	}
	if err := root.Remove(temp); err != nil {
		return nil, fmt.Errorf("retire temporary evidence archive: %w", err)
	}
	tempExists = false
	for _, path := range []string{dir, parent, s.layout.Root} {
		d, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if err := errors.Join(d.Sync(), d.Close()); err != nil {
			return nil, fmt.Errorf("sync evidence directory: %w", err)
		}
	}
	return evidence, nil
}

func (s *Store) checkExistingDiscardEvidence(id, expected string) error {
	f, err := s.openDiscardEvidence(id, expected)
	if err != nil {
		return err
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, executor.MaxWorkspaceDiscardEvidenceBytes+1))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if n > executor.MaxWorkspaceDiscardEvidenceBytes || hex.EncodeToString(sum.Sum(nil)) != expected {
		return errors.New("existing evidence archive differs from captured bytes")
	}
	return nil
}

func (s *Store) openDiscardEvidence(id, digest string) (*os.File, error) {
	raw, err := hex.DecodeString(digest)
	if err != nil || len(raw) != sha256.Size || hex.EncodeToString(raw) != digest {
		return nil, errors.New("invalid evidence archive digest")
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, ErrConflict
	}
	parent := s.layout.WorkspaceRecoveryEvidence()
	dir := filepath.Join(parent, id)
	for _, path := range []string{parent, dir} {
		if _, err := privateDirectory(path); err != nil {
			return nil, fmt.Errorf("open evidence directory: %w", err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	file, err := root.OpenFile(digest+".zip", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err := errors.Join(err, root.Close()); err != nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, fmt.Errorf("open evidence archive: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !owned(info) {
		return nil, errors.Join(errors.New("evidence archive is not an owner-only regular file"), file.Close())
	}
	return file, nil
}
