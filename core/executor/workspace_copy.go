package executor

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// copyDir recursively copies src directory to dst. Used as a pure-Go
// fallback when os.Rename fails across filesystem boundaries.
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		if d.IsDir() {
			info, err := d.Info()
			if err != nil {
				return os.MkdirAll(target, 0o755)
			}
			return os.MkdirAll(target, info.Mode().Perm())
		}
		// Copy symlinks as symlinks (preserving the link target).
		if d.Type()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("readlink %s: %w", path, err)
			}
			// Resolve to absolute, then verify the target stays within src
			// to prevent symlink escape attacks.
			absTarget := linkTarget
			if !filepath.IsAbs(absTarget) {
				absTarget = filepath.Join(filepath.Dir(path), absTarget)
			}
			absTarget, _ = filepath.Abs(absTarget)
			absSrc, _ := filepath.Abs(src)
			if !strings.HasPrefix(absTarget, absSrc+string(filepath.Separator)) && absTarget != absSrc {
				slog.Warn("copyDir: skipping symlink that escapes source tree",
					"link", path, "target", linkTarget)
				return nil
			}
			//nolint:gosec // G122: the containment check above rejects link targets that escape src; the copy source is a weft-provisioned clone dir, not attacker-controlled concurrent state.
			return os.Symlink(linkTarget, target)
		}
		// Copy regular files; skip special files (devices, sockets, etc.).
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, info.Mode())
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}
