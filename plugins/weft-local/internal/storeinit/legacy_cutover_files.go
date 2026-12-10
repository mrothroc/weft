package storeinit

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

var (
	errLegacyDestinationOccupied = errors.New("canonical store or its companion exists")
	errLegacyStageCleanup        = errors.New("cutover staging cleanup failed")
)

func optionalRegular(root *os.Root, name string) (os.FileInfo, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := storepaths.RequireRegularSingleLink(info); err != nil {
		return nil, fmt.Errorf("cannot use %q: %w", filepath.Join(root.Name(), name), err)
	}
	return info, nil
}

func (c *legacyCutover) companions(base string) ([3]os.FileInfo, error) {
	var out [3]os.FileInfo
	for i, suffix := range legacyCompanions {
		info, err := optionalRegular(c.root, base+suffix)
		if err != nil {
			return out, err
		}
		out[i] = info
	}
	return out, nil
}

func (c *legacyCutover) verifyRoot() error {
	if c.guard != nil {
		return c.guard.Verify()
	}
	info, err := os.Lstat(c.root.Name())
	if err != nil {
		return err
	}
	if !info.IsDir() || !os.SameFile(c.identity, info) {
		return errors.New("the project state directory changed")
	}
	return nil
}

func (c *legacyCutover) canonicalAbsent() error {
	if err := c.verifyRoot(); err != nil {
		return err
	}
	base := storepaths.ProjectDBFileName
	for _, suffix := range append([]string{""}, legacyCompanions...) {
		_, err := c.root.Lstat(base + suffix)
		if err == nil {
			return fmt.Errorf("%w: %q", errLegacyDestinationOccupied, filepath.Join(c.root.Name(), base+suffix))
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (c *legacyCutover) verifyFamily(source os.FileInfo, siblings [3]os.FileInfo) error {
	if err := c.verifyRoot(); err != nil {
		return err
	}
	got, err := optionalRegular(c.root, storepaths.LegacyProjectDBFileName)
	if err != nil {
		return err
	}
	if got == nil || !os.SameFile(source, got) {
		return errors.New("legacy main file changed during inspection")
	}
	existing, err := c.companions(storepaths.LegacyProjectDBFileName)
	if err != nil {
		return err
	}
	for i, now := range existing {
		if siblings[i] != nil && now != nil && !os.SameFile(siblings[i], now) {
			return errors.New("legacy companion identity changed")
		}
	}
	if existing[2] != nil {
		return errors.New("legacy rollback journal requires offline recovery")
	}
	return nil
}

func sameLegacyFile(want, got os.FileInfo) bool {
	if want == nil || got == nil {
		return want == nil && got == nil
	}
	return os.SameFile(want, got) && want.Size() == got.Size() && want.ModTime().Equal(got.ModTime())
}

func (c *legacyCutover) publish(ctx context.Context, backup string) (linked bool, stagingDir string, err error) {
	stage := ".legacy-install-" + rand.Text()
	if err := c.root.Mkdir(stage, 0700); err != nil {
		return false, "", err
	}
	staged := filepath.Join(stage, "store")
	defer func() {
		for _, entry := range []string{staged, stage} {
			if removeErr := c.root.Remove(entry); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				stagingDir = filepath.Join(c.root.Name(), stage)
				err = errors.Join(err, fmt.Errorf("%w: removing cutover staging entry %q: %w",
					errLegacyStageCleanup, filepath.Join(c.root.Name(), entry), removeErr))
			}
		}
	}()
	if err := c.stageSnapshot(backup, staged); err != nil {
		return false, "", err
	}
	if err := sqlite.CheckStandaloneSnapshot(ctx, filepath.Join(c.root.Name(), staged)); err != nil {
		return false, "", err
	}
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if err := c.verifyFamily(c.source, c.siblings); err != nil {
		return false, "", err
	}
	if err := c.canonicalAbsent(); err != nil {
		return false, "", err
	}
	if err := c.root.Link(staged, storepaths.ProjectDBFileName); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, "", errors.Join(errLegacyDestinationOccupied, err)
		}
		return false, "", err
	}
	return true, "", c.sync(".", "publish")
}

func (c *legacyCutover) stageSnapshot(backup, staged string) (err error) {
	backupLeaf := filepath.Base(backup)
	parent, err := os.Stat(filepath.Dir(backup))
	if err != nil {
		return fmt.Errorf("checking legacy backup directory: %w", err)
	}
	root, err := c.root.Stat(".")
	if err != nil {
		return fmt.Errorf("checking observed store directory: %w", err)
	}
	if !os.SameFile(parent, root) {
		return errors.New("legacy backup is outside the observed store directory")
	}
	expected, err := optionalRegular(c.root, backupLeaf)
	if err != nil || expected == nil {
		return errors.Join(err, errors.New("expected a complete standalone legacy backup"))
	}
	if siblings, err := c.companions(backupLeaf); err != nil || siblings != ([3]os.FileInfo{}) {
		return errors.Join(err, errors.New("legacy backup has unexpected companions"))
	}
	reader, err := c.root.Open(backupLeaf)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	actual, err := reader.Stat()
	if err != nil {
		return err
	}
	if !sameLegacyFile(expected, actual) {
		return errors.New("the published backup changed before copying")
	}

	out, err := c.root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err := io.Copy(out, reader); err != nil {
		return err
	}
	return out.Sync()
}

func (c *legacyCutover) archive() (string, error) {
	if err := c.verifyFamily(c.source, c.siblings); err != nil {
		return "", err
	}
	archive := ".legacy-retired-" + rand.Text()
	if err := c.root.Mkdir(archive, 0700); err != nil {
		return "", err
	}
	fullPath := filepath.Join(c.root.Name(), archive)
	if err := c.sync(".", "archive-directory"); err != nil {
		return fullPath, err
	}
	for _, suffix := range append([]string{""}, legacyCompanions...) {
		base := storepaths.LegacyProjectDBFileName + suffix
		if err := c.verifyRoot(); err != nil {
			return fullPath, err
		}
		entry, err := optionalRegular(c.root, base)
		if err != nil {
			return fullPath, err
		}
		if entry == nil && suffix != "" {
			continue
		}
		if suffix == "" && (entry == nil || !os.SameFile(c.source, entry)) {
			return fullPath, errors.New("legacy main file changed before archival")
		}
		if err := c.root.Rename(base, filepath.Join(archive, base)); err != nil {
			return fullPath, err
		}
	}
	return fullPath, errors.Join(c.sync(archive, "archive"), c.sync(".", "archive-parent"))
}

func (c *legacyCutover) sync(name, stage string) error {
	dir, err := c.root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(c.syncHandle(stage, dir), dir.Close())
}
