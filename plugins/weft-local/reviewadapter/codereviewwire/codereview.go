// Package codereview is the weft-side BYTE-EQUIVALENT MIRROR of the cloud
// plugin's project_data wire builder + generated type. Both sides emit the
// same canonical project_data bytes for a fixed logical input, so the cloud
// plugin's `source_sha` (SHA256 over the raw project_data bytes) can
// be reproduced locally for cross-process verification.
//
// Why a mirror (not an import) — per the existing pattern in
// `internal/cli/source_sha.go::computeSourceSHA`:
//
//   - weft is going OSS. It MUST NOT depend on a private Go
//     module — the build would break for any OSS contributor.
//   - The mirror is intentionally tiny: one type alias + three constructors
//     totaling a few dozen lines. The contract pin is the cross-repo SHA
//     test (see codereview_cross_repo_test.go) which pins the BYTES + the
//     hex source_sha against the same fixture the cloud plugin's wire builder
//     pins. Drift in either side ⇒ test fails on next build.
//   - Generating the spec into weft via oapi-codegen was considered and
//     rejected: it adds a private-spec-vendoring step + a generator
//     dependency to the OSS-bound weft, which is heavier than the mirror's
//     20-line maintenance cost.
//
// Stability contract: the byte output of every constructor in this package
// is part of the wire contract. Any change that alters byte output for a
// fixed input is a wire-breaking change that requires a coordinated cloud +
// client deploy (paired-PR discipline). The contract is pinned by:
//
//   - codereview_test.go — golden bytes for every constructor.
//   - codereview_cross_repo_test.go — hex source_sha pinned to the same
//     fixture as the cloud plugin's wire-shape equivalence test.
//
// A lint guard (`tools/lint-wire-payload-shape`) flags any new
// hand-rolled project_data shape in `internal/cli/`, `internal/wire/`, or
// `plugins/weft-local/` — producers MUST route here.
package codereview

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// CodeReviewProjectData is the weft-side mirror of
// reviewapigen.CodeReviewProjectData. Field NAMES, JSON TAGS, POINTER
// TYPES, and DECLARATION ORDER are byte-equivalent to the cloud's
// generated type — that's the entire reason this struct exists. DO NOT
// reorder fields, change pointer-vs-value types, or remove `omitempty`
// without updating the cloud side in lockstep and re-pinning the cross-
// repo SHA test (codereview_cross_repo_test.go).
//
// Field declaration order MUST stay alphabetical — that's the oapi-codegen
// output order on the cloud side. Go's encoding/json marshals struct
// fields in declaration order, so the on-wire key order is bound to this
// declaration order.
type CodeReviewProjectData struct {
	// BaseRef — Git base ref the diff is against, when provided.
	BaseRef *string `json:"base_ref,omitempty"`

	// Context — free-text guidance from the caller, surfaced into the
	// system prompt.
	Context *string `json:"context,omitempty"`

	// Diff — optional unified diff of the changes under review.
	Diff *string `json:"diff,omitempty"`

	// Encoding — encoding of `file_content` (default plain). Cloud generates
	// a typed enum here; we keep it as *string because weft has no need to
	// constrain the value.
	Encoding *string `json:"encoding,omitempty"`

	// FileContent — companion to FilePath. Optional encoded content.
	FileContent *string `json:"file_content,omitempty"`

	// FilePath — single-file convenience field.
	FilePath *string `json:"file_path,omitempty"`

	// Files — path-to-content map for multi-file reviews.
	Files *map[string]string `json:"files,omitempty"`

	// Language — optional language hint for the LLM.
	Language *string `json:"language,omitempty"`

	// ProjectId — optional project identifier for project-aware framework
	// generation. Note: Id NOT ID — matches oapi-codegen's lowercase-
	// initialism convention so the JSON tag `project_id` aligns; renaming
	// to ProjectID would change the JSON output, which is a wire-breaking
	// change.
	ProjectId *string `json:"project_id,omitempty"`

	// ReleaseId — optional release identifier (same naming rationale as
	// ProjectId above).
	ReleaseId *string `json:"release_id,omitempty"`

	// Scope — scope hint (free-text label like "release", "task", "branch").
	Scope *string `json:"scope,omitempty"`

	// SubmittedFiles — definitive list of file paths IN review scope.
	SubmittedFiles *[]string `json:"submitted_files,omitempty"`
}

// MarshalInline builds the wire bytes for an INLINE code-review request:
// the producer reads file contents up front and ships them in the Files
// map (when len(files) > 1) plus the legacy single-file backward-compat
// fields (file_path / file_content). Mirrors the cloud builder's
// wireshape.CodeReviewInline.
//
// Semantics:
//   - files MUST be non-empty (returns an error otherwise).
//   - primaryPath MUST be a key in files; otherwise error. The named
//     primary file's content is emitted as file_path / file_content for
//     backward compat with single-file consumers; the Files map is
//     emitted only when there is more than one file (preserves byte-
//     equivalence with the legacy single-file producer shape).
//   - guidance / projectID / releaseID emitted only when non-empty.
//
// Returns canonical wire bytes ready to embed as `project_data` in a
// CreateSessionRequest, or an error.
func MarshalInline(files map[string]string, primaryPath, guidance, projectID, releaseID string) ([]byte, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("codereview: MarshalInline requires at least one file")
	}
	primaryContent, ok := files[primaryPath]
	if !ok {
		return nil, fmt.Errorf("codereview: MarshalInline primaryPath %q is not a key in files", primaryPath)
	}
	payload := CodeReviewProjectData{
		FilePath:    ptrString(primaryPath),
		FileContent: ptrString(primaryContent),
	}
	if guidance != "" {
		payload.Context = ptrString(guidance)
	}
	if projectID != "" {
		payload.ProjectId = ptrString(projectID)
	}
	if releaseID != "" {
		payload.ReleaseId = ptrString(releaseID)
	}
	if len(files) > 1 {
		copied := make(map[string]string, len(files))
		for k, v := range files {
			copied[k] = v
		}
		payload.Files = &copied
	}
	return marshalCanonical(payload)
}

// (MarshalFilesMap was deleted in an earlier cleanup — see source_sha.go
// for the rationale. The CLI source_sha helper now routes through
// MarshalInline so producer and comparator hash the SAME canonical wire
// shape. The cloud-side mirror wireshape.CodeReviewFilesMap survives only
// as dead code with its own tests; a follow-up task can drop it once a
// deploy window opens.)

// MarshalSlim builds the wire bytes for the worker-style review where
// file contents are NOT inlined; the agentic reviewer fetches contents
// lazily via SSE ToolBridge. Mirrors wireshape.CodeReviewSlim.
//
// submittedFiles is normalized (trimmed, slash-cleaned, sorted,
// deduplicated) before serialization for byte determinism.
//
// Never returns nil bytes — an all-empty call yields `{}` so the cloud
// handler always sees a populated project_data.
func MarshalSlim(submittedFiles []string, scope, baseRef, context string) ([]byte, error) {
	payload := CodeReviewProjectData{}
	normalized := normalizeSubmittedFiles(submittedFiles)
	if len(normalized) > 0 {
		payload.SubmittedFiles = &normalized
	}
	if scope = strings.TrimSpace(scope); scope != "" {
		payload.Scope = ptrString(scope)
	}
	if baseRef = strings.TrimSpace(baseRef); baseRef != "" {
		payload.BaseRef = ptrString(baseRef)
	}
	if context = strings.TrimSpace(context); context != "" {
		payload.Context = ptrString(context)
	}
	return marshalCanonical(payload)
}

// marshalCanonical is the single json.Marshal call site so future changes
// to canonicalization (e.g. switching to a deterministic JSON library)
// happen in exactly one place. Mirrors wireshape.marshalCanonical.
func marshalCanonical(v CodeReviewProjectData) ([]byte, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("codereview: marshal CodeReviewProjectData: %w", err)
	}
	return out, nil
}

// normalizeSubmittedFiles returns a sorted, deduplicated list of cleaned
// forward-slash relative paths. Empty input returns nil so the omitempty
// pointer field drops cleanly from the output. Mirrors the cloud helper of
// the same name in pkg/review/wireshape.
func normalizeSubmittedFiles(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || p == "." {
			continue
		}
		p = strings.ReplaceAll(p, "\\", "/")
		p = strings.TrimPrefix(p, "./")
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// ptrString returns &s. Inlined locally to avoid pulling in a generics
// helper for a one-line pointer cast.
func ptrString(s string) *string {
	return &s
}
