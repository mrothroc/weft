package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func init() {
	pluginCmd := &cobra.Command{
		Use:   "plugin",
		Short: "Manage plugins",
	}

	pluginCmd.AddCommand(pluginListV2Cmd())
	pluginCmd.AddCommand(pluginCheckCmd())
	pluginCmd.AddCommand(pluginInstallCmd())
	pluginCmd.AddCommand(pluginSearchCmd())
	pluginCmd.AddCommand(pluginUpdateCmd())
	// `remove` also answers to `uninstall` (Aliases). Consolidated into one
	// command so both spellings share the asset-prune + pre_uninstall-notice
	// path; the former hand-rolled `uninstall` did neither.
	pluginCmd.AddCommand(pluginRemoveCmd())
	pluginCmd.AddCommand(pluginReloadCmd())

	rootCmd.AddCommand(pluginCmd)
}

func (location projectLocation) pluginInstallBase() (string, error) {
	root, err := location.requireRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".weft", "plugins"), nil
}

// copyDirDstFile is the destination file handle copyDir writes a regular file
// to. It exists so tests can inject a Close failure after a successful copy.
type copyDirDstFile interface {
	io.Writer
	Close() error
}

// copyDirOpenDst opens the destination file copyDir writes to. It is a
// package-level seam so tests can force a Close failure.
var copyDirOpenDst = func(name string, flag int, perm fs.FileMode) (copyDirDstFile, error) {
	return os.OpenFile(name, flag, perm)
}

// copyDir copies a directory tree from src to dst using streaming I/O.
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}

		targetPath := filepath.Join(dst, relPath)

		if d.IsDir() {
			return os.MkdirAll(targetPath, 0755)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(linkTarget) {
				return fmt.Errorf("refusing to copy symlink %s: absolute target %s escapes destination", relPath, linkTarget)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(targetPath), linkTarget))
			cleanDst := filepath.Clean(dst)
			if !strings.HasPrefix(resolved, cleanDst+string(os.PathSeparator)) && resolved != cleanDst {
				return fmt.Errorf("refusing to copy symlink %s: target %s escapes destination", relPath, linkTarget)
			}
			// WalkDir visits the parent directory before its entries, so
			// filepath.Dir(targetPath) already exists in dst.
			//nolint:gosec // G122: the containment check above rejects link targets that escape dst; dst is a freshly-created temp dir owned by this process (not attacker-controlled concurrent state) and WalkDir does not follow symlinks, so the walked path cannot be redirected.
			return os.Symlink(linkTarget, targetPath)
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		srcFile, err := os.Open(path)
		if err != nil {
			return err
		}
		defer srcFile.Close()

		dstFile, err := copyDirOpenDst(targetPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}

		_, copyErr := io.Copy(dstFile, srcFile)
		if copyErr != nil {
			// Preserve the copy error; a Close failure is folded in rather than
			// replacing the more specific copy error.
			return errors.Join(copyErr, dstFile.Close())
		}
		if closeErr := dstFile.Close(); closeErr != nil {
			return fmt.Errorf("closing copied file %s: %w", targetPath, closeErr)
		}
		return nil
	})
}
