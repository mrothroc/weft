// Package gitcompat owns the supported Git minimum and version checks.
package gitcompat

import (
	"strconv"
	"strings"
)

// MinimumVersion is required by worktree list --porcelain -z.
const MinimumVersion = "2.36.0"

// LazyFetchEnvVersion is the first release to honor GIT_NO_LAZY_FETCH
// (git.txt at v2.45.0; absent at v2.44.0).
const LazyFetchEnvVersion = "2.45.0"

// FsckReferencesSwitchVersion is the first release whose fsck documents
// --[no-]references (git-fsck.adoc at v2.50.0; absent at v2.49.0).
const FsckReferencesSwitchVersion = "2.50.0"

// ParseVersion parses bounded Git version output, including vendor suffixes.
func ParseVersion(output string) ([3]int, bool) {
	var version [3]int
	if len(output) > 256 || !strings.HasPrefix(output, "git version ") || !strings.HasSuffix(output, "\n") {
		return version, false
	}
	text := strings.TrimSuffix(strings.TrimPrefix(output, "git version "), "\n")
	if strings.ContainsAny(text, "\x00\r\n") {
		return version, false
	}
	for i := range version {
		digits := 0
		for digits < len(text) && text[digits] >= '0' && text[digits] <= '9' {
			digits++
		}
		if digits == 0 || digits > 4 {
			return version, false
		}
		version[i], _ = strconv.Atoi(text[:digits])
		text = text[digits:]
		if text == "" {
			return version, i >= 1
		}
		if i < 2 && len(text) > 1 && text[0] == '.' && text[1] >= '0' && text[1] <= '9' {
			text = text[1:]
			continue
		}
		return version, i >= 1 && strings.ContainsRune(". +-", rune(text[0]))
	}
	return version, false
}
