// Package lintwalk holds the canonical directory-skip predicate shared by
// the purity-class scanners under tools/ (lint-core-purity and
// domain-import-inventory, including the pending-fail test gate in
// tools/lint-core-purity/pending_test.go). Keeping one definition prevents
// the hard gate, the report mode, the pending gate, and the informational
// inventory from drifting on what "in scope" means.
package lintwalk

import "strings"

// SkipDir reports whether a directory subtree should be excluded from
// purity-class scans:
//
//   - vendor: vendored third-party code is not ours to lint.
//   - testdata: fixtures intentionally contain violations (allowlist files,
//     offender snippets) and must not trip the guards that consume them.
//   - hidden trees (".git", ".claude", ...): local tooling state; agent
//     worktrees under .claude/worktrees carry transient copies of the repo
//     that would double-report every violation.
//
// NOTE: tools/lint-comment-id-leak deliberately does NOT share this
// predicate. Its contract differs: leaked work-item IDs inside committed
// testdata fixtures are real OSS leaks, so that walker must scan testdata/
// (and it additionally skips node_modules). See skipDir in
// tools/lint-comment-id-leak/main.go before unifying the two.
func SkipDir(name string) bool {
	return name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".")
}
