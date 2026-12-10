package adhoclease

import (
	"errors"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// AuthorityRootKey records where the store's issuer authority lives. It is
// advisory: recovery reports it to the operator and never opens it.
const AuthorityRootKey = "adhoc_authority_root"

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
