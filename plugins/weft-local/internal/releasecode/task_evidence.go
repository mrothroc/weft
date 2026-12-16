package releasecode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/plugins/weft-local/sourcefile"
)

// ErrReviewRepositoryIdentityUnavailable identifies a missing or unresolvable
// review repository locator.
var ErrReviewRepositoryIdentityUnavailable = errors.New("reviewed repository identity is unavailable")

// TaskEvidence extends the commit and coverage record with the exact reviewed
// base. It is stored on the task's code review result by an independent
// reviewer. The evaluator and actor fields identify the issuer.
type TaskEvidence struct {
	Evidence
	Request *TaskRequest `json:"task_request,omitempty"`
	Base    string       `json:"reviewed_base_sha"`
}

func DecodeTaskEvidence(raw string) (TaskEvidence, error) {
	var evidence TaskEvidence
	err := jsonstrict.Decode([]byte(raw), &evidence)
	return evidence, err
}

// VerifyResult binds the reviewed scope and blob roster to the submitted
// repository and commit interval. Deleted files are covered by their base blobs.
func (e TaskEvidence) VerifyResult(ctx context.Context, projectID, repository, base, head string) error {
	if !validReviewRoot(e.Root) {
		return ErrReviewRepositoryIdentityUnavailable
	}
	if err := e.Validate(projectID, ""); err != nil {
		return err
	}
	if e.Evaluator != "independent" || strings.TrimSpace(e.Actor) == "" {
		return errors.New("independent reviewer provenance is required")
	}
	if e.Base != base || e.Commit != head || !validHex(e.Base, 40, 64) {
		return errors.New("reviewed base or head differs from the retained result")
	}
	common, err := Git(ctx, e.Root, 4096, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return errors.Join(ErrReviewRepositoryIdentityUnavailable, err)
	}
	commonDir := strings.TrimSuffix(string(common), "\n")
	if !filepath.IsAbs(commonDir) {
		return ErrReviewRepositoryIdentityUnavailable
	}
	canonical, err := filepath.EvalSymlinks(commonDir)
	if err != nil {
		return errors.Join(ErrReviewRepositoryIdentityUnavailable, err)
	}
	if canonical != repository {
		return errors.New("reviewed repository differs from the retained result")
	}
	roster, err := ResultRoster(ctx, repository, base, head)
	if err != nil {
		return err
	}
	if len(roster) != len(e.Files) {
		return errors.New("review does not cover the whole result")
	}
	commits := make(map[string]string, len(roster))
	for _, file := range roster {
		commits[file.Path] = file.BlobCommit(base, head)
	}
	var total int64
	for _, file := range e.Files {
		commit, ok := commits[file.Path]
		if !ok {
			return errors.New("reviewed file roster differs from the result")
		}
		blob, err := Blob(ctx, repository, commit, file.Path)
		if err != nil {
			return err
		}
		total += int64(len(blob))
		if total > MaxBytes() || int64(len(blob)) != file.Bytes || Hash(blob) != file.SHA256 {
			return fmt.Errorf("reviewed file %q does not match the bounded commit evidence", file.Path)
		}
	}
	return nil
}

// ResultFile identifies a changed path in the exact base-to-head interval.
type ResultFile struct{ Path, Status string }

func (f ResultFile) BlobCommit(base, head string) string {
	if f.Status == "D" {
		return base
	}
	return head
}

// ResultRoster enumerates additions, modifications, and deletions without rename inference.
func ResultRoster(ctx context.Context, repository, base, head string) ([]ResultFile, error) {
	paths, err := Git(ctx, repository, MaxBytes(), "diff", "--name-status", "-z",
		"--no-renames", "--no-ext-diff", "--no-textconv", base, head, "--")
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	fields := bytes.Split(bytes.TrimSuffix(paths, []byte{0}), []byte{0})
	if len(fields)%2 != 0 {
		return nil, errors.New("invalid Git result roster")
	}
	roster := make([]ResultFile, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		roster = append(roster, ResultFile{Path: string(fields[i+1]), Status: string(fields[i])})
	}
	return roster, nil
}

// BuildTaskEvidence reads the full committed interval and binds it to the supplied review attempt.
func BuildTaskEvidence(ctx context.Context, root, baseRef, head, project, attempt string) (TaskEvidence, []sourcefile.File, error) {
	var e TaskEvidence
	top, err := Git(ctx, root, 4096, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSuffix(string(top), "\n") != root {
		return e, nil, errors.New("task review root must be the checkout root")
	}
	base, err := Git(ctx, root, 256, "rev-parse", "--verify", "--end-of-options", baseRef+"^{commit}")
	if err != nil {
		return e, nil, fmt.Errorf("resolve task review base: %w", err)
	}
	e.Base = strings.TrimSpace(string(base))
	if !validHex(head, 40, 64) {
		return e, nil, errors.New("invalid task review head")
	}
	e.Version, e.Root, e.ProjectID, e.AttemptID, e.Commit = Version1, root, project, attempt, head
	if _, err := Git(ctx, root, 256, "merge-base", "--is-ancestor", e.Base, e.Commit); err != nil {
		return e, nil, errors.New("task review base must be an ancestor of HEAD")
	}
	roster, err := ResultRoster(ctx, root, e.Base, e.Commit)
	if err != nil {
		return e, nil, err
	}
	if len(roster) == 0 {
		return e, nil, errors.New("task review needs a nonempty result")
	}
	files := make([]sourcefile.File, 0, len(roster))
	var total int64
	for _, file := range roster {
		blob, err := Blob(ctx, root, file.BlobCommit(e.Base, e.Commit), file.Path)
		if err != nil {
			return e, nil, err
		}
		total += int64(len(blob))
		if total > MaxBytes() || !utf8.ValidString(file.Path) || !utf8.Valid(blob) || bytes.IndexByte(blob, 0) >= 0 {
			return e, nil, fmt.Errorf("unsupported text input or review budget exceeded at %q", file.Path)
		}
		e.Declared = append(e.Declared, file.Path)
		e.Files = append(e.Files, File{Path: file.Path, Bytes: int64(len(blob)), SHA256: Hash(blob)})
		files = append(files, sourcefile.File{Path: file.Path, Content: string(blob)})
	}
	return e, files, nil
}
