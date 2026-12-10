// Package pathutil provides domain-neutral path-confinement primitives used
// by the stdio code.review handler
// (plugins/weft-local/handlers_knowledge.go).
//
// Both call sites must confine caller-supplied file paths to an allowlisted
// root before reading them off disk — an LLM agent reaches both surfaces over
// MCP/stdio, so a naive strings.HasPrefix check (or an unresolved-symlink
// check) is a real out-of-root read vector. Consolidating the logic here keeps
// the security semantics — absolute + cleaned + EvalSymlinks-resolved +
// component-wise containment — identical across both surfaces.
package pathutil

import (
	"path/filepath"
	"strings"
)

// Resolve returns the absolute, symlink-resolved form of p, used to anchor
// path-confinement checks. It fails closed: if p does not exist (or any other
// filepath.Abs / filepath.EvalSymlinks error occurs) it returns an error and
// callers MUST treat that as "not allowed" rather than falling back to a
// lexical form.
//
// This is the strict primitive used when the path is expected to exist on disk
// (a configured review root, a caller-supplied root, or a file about to be
// read). Use Within for the actual containment decision against the resolved
// values.
func Resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// Within reports whether candidate is root itself or nested under it. Both
// inputs MUST already be absolute and symlink-resolved (see Resolve) — Within
// performs no further normalization, so the caller controls exactly which
// canonical form clears the allowlist (closing the TOCTOU window where a path
// is approved in one resolution and read in another).
//
// Containment is decided component-wise via filepath.Rel: candidate is within
// root when the relative path is neither ".." nor begins with "../". This is
// robust against the sibling-directory prefix collision (/tmp/foo vs
// /tmp/foobar) that a strings.HasPrefix(root) check mishandles, and treats ".."
// as a path component so a legitimately-named "..hidden" directory is not
// misread as a parent-traversal segment.
func Within(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if filepath.IsAbs(rel) {
		// Different volumes on Windows: not within.
		return false
	}
	return true
}

// IsWithin reports whether path is contained inside root (or equals it),
// resolving both sides best-effort. Unlike Within (which requires pre-resolved
// inputs), IsWithin normalizes each side itself: absolute + cleaned, then
// EvalSymlinks-resolved when the path exists on disk, falling back to the
// lexical Clean form when it does not. This makes IsWithin usable for callers
// that may pass synthetic / yet-to-be-created paths (e.g. an explicit review
// root argument, or a derived common-ancestor directory).
//
// The five edge cases it is robust against:
//
//  1. Sibling-directory prefix collisions (/tmp/foo accepting /tmp/foobar/baz).
//  2. Trailing path separators on the root (/tmp/foo/ vs /tmp/foo).
//  3. Relative-form path input (`./sub/file.go`) — resolved against the
//     current working directory before comparison.
//  4. Unclean path segments (`/foo/./bar`, `/foo/../bar`) — cleaned before
//     comparison, so `..` escapes from the root are rejected.
//  5. Symlinks inside the root whose target resolves outside the root —
//     resolved via filepath.EvalSymlinks so they cannot smuggle out-of-root
//     access past the allowlist.
func IsWithin(path, root string) bool {
	cleanRoot, ok := absClean(root)
	if !ok {
		cleanRoot = filepath.Clean(root)
	}
	cleanPath, ok := absClean(path)
	if !ok {
		cleanPath = filepath.Clean(path)
	}

	// Resolve symlinks on both sides when the paths exist. EvalSymlinks
	// returns an error for non-existent paths, in which case we keep the
	// lexical Clean form — this keeps the function usable for synthetic /
	// yet-to-be-created paths.
	if resolved, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		cleanRoot = resolved
	}
	if resolved, err := filepath.EvalSymlinks(cleanPath); err == nil {
		cleanPath = resolved
	}

	return Within(cleanRoot, cleanPath)
}

// absClean returns filepath.Abs(filepath.Clean(p)) and reports whether it
// succeeded.
func absClean(p string) (string, bool) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	return filepath.Clean(abs), true
}
