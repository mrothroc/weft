package cli

import (
	"errors"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/storepaths"
)

// resolveAdhocJournal resolves the administrative enrollment journal for a
// source. Enrollment is an operator provisioning surface over the source's own
// daemon journal; dispatch-time run state is resolved separately.
func resolveAdhocJournal(root string) (source, journal string, err error) {
	if !filepath.IsAbs(root) || explicitDBSelection() {
		return "", "", enrollmentFailure("adhoc_enrollment_invalid_argument")
	}
	physical, err := executor.CanonicalWorktreePath(root)
	if err != nil {
		return "", "", enrollmentFailure("adhoc_enrollment_invalid_argument")
	}
	source = filepath.FromSlash(physical)
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return "", "", enrollmentFailure("adhoc_enrollment_invalid_argument")
	}
	return source, filepath.Join(source, storepaths.DirName, storepaths.DaemonDBFileName), nil
}

// validateIssuerJournalScope is a non-creating preflight shared by the static
// administrative entries. Refuse redirection before placement diagnostics,
// tracking allocation or any SQLite open. The native owner repeats its checks.
func validateIssuerJournalScope(journal string) error {
	if !filepath.IsAbs(journal) {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	for _, path := range []string{filepath.Dir(journal), journal} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		physical, err := filepath.EvalSymlinks(path)
		if err != nil || physical != path || info.Mode()&os.ModeSymlink != 0 {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
		if path != journal && !info.IsDir() {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
		if path == journal && !info.Mode().IsRegular() {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
	}
	return nil
}
