package plugin

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

var renameDir = os.Rename

// AtomicReplaceDir atomically replaces destDir with stagingDir. If destDir
// exists it is first renamed to a sibling backup; the new dir is moved into
// place; on success the backup is deleted; if the move fails the backup is
// restored so destDir is never left missing. stagingDir and destDir must be
// on the same filesystem (callers create staging in destDir's parent).
//
// The restore-on-failure path handles rename ERRORS. It does not (and
// cannot) make the two renames a single atomic step: a crash (SIGKILL,
// power loss) between them can leave destDir absent while the previous
// contents survive at the sibling "<destDir>.old-<nanos>" backup, which a
// caller can recover manually. This window is inherent to rename-based
// replacement and is an accepted trade-off.
func AtomicReplaceDir(stagingDir, destDir string) error {
	var backup string
	if _, err := os.Stat(destDir); err == nil {
		backup = destDir + ".old-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err := os.Rename(destDir, backup); err != nil {
			return fmt.Errorf("backing up existing directory: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	if err := renameDir(stagingDir, destDir); err != nil {
		if backup != "" {
			_ = os.Rename(backup, destDir)
		}
		return err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return nil
}
