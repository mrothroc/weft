#!/usr/bin/env bash
# go-toolchain-pin.sh — single source of truth for resolving the ACTIVE Go
# toolchain pin, read from the `toolchain` directive of go.work (falling back to
# go.mod outside workspace mode). Sourced, never executed.
#
# Consumers (both source this file instead of restating the version):
#   - internal/scripts/lint-gofmt          — canonical formatter resolution
#                                            (ADR 0005)
#   - internal/scripts/check-build-toolchain — the build-toolchain pre-flight
#
# The version lives in the go.work/go.mod directive and nowhere else. A copy of
# the version string in either consumer would be exactly the hand-maintained-fact
# drift class this repository keeps filing tasks about.
#
# Usage:
#   . "<repo>/internal/scripts/go-toolchain-pin.sh"
#   if ! go_toolchain_pin_resolve "$repo_root"; then
#       <caller refuses with "$pin_reason" as the reason>
#   fi
#
# The function is called DIRECTLY (never inside $( )) so the globals it sets
# survive; a command substitution would resolve them in a subshell and leave the
# caller's copy at its default.
#
# On success (return 0) sets:
#   pin        — the directive value verbatim, e.g. go1.N.P
#   pin_source — the file the directive came from (absolute path, or the
#                unresolved-workspace placeholder), for refusal messages
#
# On failure (return 1) sets:
#   pin_reason — ONE reason line for the caller's refusal message
# and leaves `pin` set to the best-known value ("unknown" when nothing could be
# read) and `pin_source` to the source known at that point. The caller owns the
# refusal wording and the exit code (both current callers use exit 2 — "cannot
# evaluate", per internal/scripts/AGENTS.md).
#
# Why the directive and not `go env GOROOT`/PATH: automatic toolchain selection
# only switches UP. An ambient Go newer than the pin wins, so the pin is a FLOOR
# and plain `go env GOROOT` cannot establish it. `go work edit -print` /
# `go mod edit -print` is used because older `go work edit -json` omits the
# Toolchain field even when the directive exists.
#
# This file is SOURCED, so `pin`/`pin_source`/`pin_reason` are outputs for the
# caller, not local scratch: shellcheck sees them as unused in this script by
# design.
go_toolchain_pin_resolve() {
    local root="${1:-$PWD}"
    local workspace metadata
    # shellcheck disable=SC2034
    pin="unknown"
    pin_source="go.work/go.mod (workspace selection unresolved)"
    # shellcheck disable=SC2034
    pin_reason="toolchain pin resolution failed"
    if ! workspace="$(go env GOWORK 2>&1)"; then
        pin_reason="cannot determine active workspace: $workspace"
        return 1
    fi
    if [ -n "$workspace" ] && [ "$workspace" != "off" ]; then
        pin_source="$workspace"
        if ! metadata="$(go work edit -print "$pin_source" 2>&1)"; then
            pin_reason="cannot read toolchain directive: $metadata"
            return 1
        fi
    else
        pin_source="$root/go.mod"
        if ! metadata="$(go mod edit -print "$pin_source" 2>&1)"; then
            pin_reason="cannot read toolchain directive: $metadata"
            return 1
        fi
    fi

    pin="$(printf '%s\n' "$metadata" | awk '$1 == "toolchain" {print $2}')"
    if [[ ! "$pin" =~ ^go[0-9][a-zA-Z0-9.]*$ ]]; then
        # shellcheck disable=SC2034  # read by the sourcing caller (lint-gofmt,
        # check-build-toolchain); this function only produces the reason text.
        pin_reason="missing or unsupported toolchain directive (${pin:-empty}); an explicit Go toolchain pin is required"
        return 1
    fi
    return 0
}
