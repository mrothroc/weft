#!/usr/bin/env bash
# file-length-config.sh — single source of truth for the .go file-length
# guard, shared by:
#   - .githooks/pre-commit            (staged-only scanner)
#   - internal/scripts/lint-file-length (whole-tree scanner invoked by
#                                        `make lint-file-length` and
#                                        `make check`)
#
# v7.19 consolidation folded the previously-duplicated
# constants and exclusion patterns into this file. Bumping a cap or adding
# an exclusion pattern here propagates to BOTH consumers on their next
# invocation, eliminating the user-facing "I can commit but I can't push"
# drift surface flagged by v7.18 code-review session 4da94d3f.
#
# This file is sourced, NOT executed. Both consumers `cd "$(git rev-parse
# --show-toplevel)"` before sourcing, so the path is stable.

# ---------------------------------------------------------------------------
# Caps — must stay in sync across consumers.
#
# Bumping either of these requires explicit justification: the v7.18
# architectural meta set these values after
# splitting the long-standing offenders, and the allowlist at
# internal/scripts/file-length-allowlist.txt has a monotonic-shrink invariant
# precisely so the caps stay meaningful.
# ---------------------------------------------------------------------------
export FILE_LENGTH_MAX_LINES=1000
export FILE_LENGTH_TEST_MAX_LINES=1500

# ---------------------------------------------------------------------------
# Exclusion patterns — REGEX form used by the whole-tree scanner.
#
# `grep -E` consumes this when scoping `git ls-files` to candidate files.
# The shell-GLOB equivalent below (file_length_excluded_by_name) is used
# by the per-file pre-commit loop; both forms MUST always agree on which
# paths are exempt. Adding a new exclusion means editing BOTH this regex
# AND the case-pattern function below in the same commit.
# ---------------------------------------------------------------------------
export FILE_LENGTH_EXCLUDE_REGEX='(^|/)vendor/|(^|/)gen/|_generated\.go$|_gen\.go$|\.gen\.go$|\.pb\.go$'

# ---------------------------------------------------------------------------
# Per-file exclusion (GLOB form) — used by .githooks/pre-commit's per-file
# loop. The shell-case patterns are the native fit for that loop's
# `continue`-on-match flow control. Must agree exactly with
# FILE_LENGTH_EXCLUDE_REGEX above.
#
# The two `gen/*` and `vendor/*` cases that lack a leading `*/` cover the
# repo-root case (e.g. `gen/foo.go` at the repository root); the `*/gen/*`
# and `*/vendor/*` cases cover the nested case. Both forms must always
# agree with FILE_LENGTH_EXCLUDE_REGEX's `(^|/)gen/` and `(^|/)vendor/`
# alternation. Initial v7.19 cut was missing the root-level `gen/*` case
# (caught by cloud code review session 9658a61d-a1dc-4717-816a-e243c4c345d8
# while reviewing this file).
#
# Returns 0 (true) if the path should be excluded by FILENAME pattern,
# 1 (false) otherwise. Does NOT consider the "// Code generated ... DO
# NOT EDIT" content marker — that's a separate function below.
# ---------------------------------------------------------------------------
file_length_excluded_by_name() {
    case "$1" in
        */vendor/*|vendor/*|*/gen/*|gen/*|*_generated.go|*_gen.go|*.gen.go|*.pb.go) return 0 ;;
        *) return 1 ;;
    esac
}

# ---------------------------------------------------------------------------
# Per-file generated-marker check — returns 0 if $1 has Go's canonical
# "// Code generated ... DO NOT EDIT" header in its first 30 lines. Per
# https://pkg.go.dev/cmd/go#hdr-Generate_Go_files_by_processing_source
# the marker can appear anywhere before the first non-comment, non-blank
# line. 30 lines covers the common long-copyright-header case (Apache-2.0
# boilerplate is ~13 lines) without paying the cost of a full-file read.
#
# Catches generator outputs that don't follow the *_gen.go naming
# convention — notably oapi-codegen's gen_server.go.
#
# `--` is passed to head + grep to guard against pathological filenames
# starting with a hyphen (defense-in-depth — Go's `git ls-files` output
# never contains a leading hyphen on a tracked path, but the helper
# should not assume that).
# ---------------------------------------------------------------------------
file_length_has_generated_marker() {
    head -n 30 -- "$1" 2>/dev/null | grep -qE -- '^// Code generated .* DO NOT EDIT\.?$'
}

# ---------------------------------------------------------------------------
# Per-file cap resolution — *_test.go files get FILE_LENGTH_TEST_MAX_LINES
# (table-driven tests need more headroom); everything else gets
# FILE_LENGTH_MAX_LINES.
# ---------------------------------------------------------------------------
file_length_cap_for() {
    case "$1" in
        *_test.go) printf '%s' "$FILE_LENGTH_TEST_MAX_LINES" ;;
        *)         printf '%s' "$FILE_LENGTH_MAX_LINES" ;;
    esac
}

# ---------------------------------------------------------------------------
# file_length_count_lines $1 — prints the raw line count of $1 with any
# leading whitespace stripped. macOS `wc -l` pads with spaces (`     53`)
# while GNU `wc -l` does not; consumers comparing the value with `-gt`
# would error on the padded form. This helper normalises both platforms.
#
# Falls back to 0 on read error (e.g. transient ENOENT during a partial
# git operation). The cap-comparison logic in both consumers tolerates
# the false-pass — the file was missing, so it can't be over the cap.
# ---------------------------------------------------------------------------
file_length_count_lines() {
    local n
    n="$(wc -l < "$1" 2>/dev/null)"
    # Strip ALL whitespace (macOS `wc -l` pads with leading spaces, GNU `wc`
    # does not). Bash-native `${var//pattern/}` substitution avoids a
    # per-file `tr` fork — meaningful in large repos where this helper
    # is invoked once per tracked .go file.
    n="${n//[[:space:]]/}"
    printf '%s' "${n:-0}"
}

# ---------------------------------------------------------------------------
# Explicit per-file allowlist (internal/scripts/file-length-allowlist.txt) — the
# sanctioned over-cap set. Honored by BOTH consumers so the staged-only
# pre-commit hook and the whole-tree scanner agree on which over-cap files
# are allowed. Previously this lived ONLY in internal/scripts/lint-file-length,
# so the pre-commit hook blocked commits that touched an allowlisted file even
# though `make check`/lint-file-length passed it — the exact "I can't commit but
# make check is green" drift this shared config exists to prevent.
#
# LINT_FILE_LENGTH_ALLOWLIST overrides the path (used by tests). Loaded once
# at source time (both consumers `cd` to the repo root before sourcing, so the
# relative path is stable) into FILE_LENGTH_ALLOWLIST_PATHS — a newline set,
# comment/blank-stripped, trailing-comment-stripped, trimmed, sorted-unique.
# ---------------------------------------------------------------------------
FILE_LENGTH_ALLOWLIST_FILE="${LINT_FILE_LENGTH_ALLOWLIST:-internal/scripts/file-length-allowlist.txt}"
FILE_LENGTH_ALLOWLIST_PATHS=""
if [ -f "$FILE_LENGTH_ALLOWLIST_FILE" ]; then
    FILE_LENGTH_ALLOWLIST_PATHS="$(grep -vE '^[[:space:]]*(#|$)' "$FILE_LENGTH_ALLOWLIST_FILE" | sed -E 's/[[:space:]]+#.*$//' | sed -E 's/^[[:space:]]+|[[:space:]]+$//g' | sort -u || true)"
fi

# file_length_explicitly_allowlisted $1 — returns 0 (true) if $1 is named in
# the explicit allowlist, 1 (false) otherwise. Exact-match (grep -Fxq).
file_length_explicitly_allowlisted() {
    [ -n "$FILE_LENGTH_ALLOWLIST_PATHS" ] || return 1
    printf '%s\n' "$FILE_LENGTH_ALLOWLIST_PATHS" | grep -Fxq "$1"
}
