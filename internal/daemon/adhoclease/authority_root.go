package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// AuthorityRootKey records the physical parent of the issuer directory.
// Enrollment can veto a different destination but never follows the record.
const AuthorityRootKey = "adhoc_authority_root"

const EnrollmentAuthorityRootMismatchKind = "adhoc_enrollment_authority_root_mismatch"

// ReadAuthorityRoot reads the locator on the caller's journal snapshot.
// First use and older stores can lack the key. A failed read is never absence.
func ReadAuthorityRoot(ctx context.Context, q rowReader) (string, bool, error) {
	var root string
	err := q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key=?`, AuthorityRootKey).Scan(&root)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return root, err == nil, err
}

// ForEnrollment applies the administrative check to every reclassification,
// including those after a source owner handoff. Dispatch keeps its own advice.
func (cfg Config) ForEnrollment() Config {
	cfg.checkEnrollmentRoot = true
	return cfg
}

func checkAuthorityRoot(ctx context.Context, q rowReader, parent string, required bool) error {
	recorded, ok, err := ReadAuthorityRoot(ctx, q)
	if err != nil {
		return enrollmentMetadataFailure(err)
	}
	if !ok {
		if required {
			return enrollmentRecovery()
		}
		return nil
	}
	if recorded != parent {
		return daemonproto.ErrorWithKind("CONFLICT", "ad hoc authority root differs from the recorded root", EnrollmentAuthorityRootMismatchKind)
	}
	return nil
}

const maxRecordedAuthorityRoot = 4096

// CheckRecordedAuthorityRoot admits a recorded authority root for suggestion only:
// clean, absolute, valid UTF-8 without control characters, bounded, and a real
// owner-only directory owned by this user.
func CheckRecordedAuthorityRoot(root string) error {
	if root == "" || len(root) > maxRecordedAuthorityRoot || !utf8.ValidString(root) ||
		strings.IndexFunc(root, unicode.IsControl) >= 0 || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.New("recorded authority root is not a clean absolute path")
	}
	_, err := privateDirectory(root)
	return err
}
