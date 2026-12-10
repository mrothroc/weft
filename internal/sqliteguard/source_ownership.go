package sqliteguard

import (
	"errors"
	"os"
	"path/filepath"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// verifySourceOwnership is observation only. Resolve aliases before checking
// both the source and its physical parent. An absent source has no file owner;
// its parent still must belong to the operator. Existing-only owner verification
// separately refuses a missing migration source before opening a session.
func verifySourceOwnership(path string, uid int, stat func(string) (os.FileInfo, error)) error {
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		parent, e := filepath.EvalSymlinks(filepath.Dir(path))
		if e != nil {
			return e
		}
		info, e := stat(parent)
		if e != nil {
			return e
		}
		if !info.IsDir() || !sourceOwnedBy(info, uid) {
			return errors.New("migration source parent is not operator-owned")
		}
		return nil
	}
	if err != nil {
		return err
	}
	info, err := stat(resolved)
	if err != nil {
		return err
	}
	parent, err := stat(filepath.Dir(resolved))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !parent.IsDir() || !sourceOwnedBy(info, uid) || !sourceOwnedBy(parent, uid) {
		return errors.New("migration source or parent is not operator-owned")
	}
	return nil
}

func sourceOwnershipPreflight(method string, p public.MaintenanceRequest, path string, uid int, stat func(string) (os.FileInfo, error)) error {
	if err := verifySourceOwnership(path, uid, stat); err != nil {
		return public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", method, p.OperationID, p.Session.SessionID)
	}
	return nil
}
