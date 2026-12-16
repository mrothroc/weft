// Package releasecode defines the provider-neutral release review evidence contract.
package releasecode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"strings"
)

// Version is the deployed release contract. Legacy evidence and task
// results share the original file-level encoding.
const Version = Version2
const Version1 = 1

type Provider struct {
	ID               string `json:"provider_id"`
	Source           string `json:"source_tier"`
	Evaluator        string `json:"evaluator_kind"`
	EvaluatorVersion string `json:"evaluator_version"`
	PolicyVersion    string `json:"policy_version"`
}
type File struct {
	Path             string `json:"path"`
	Bytes            int64  `json:"bytes"`
	SHA256           string `json:"sha256"`
	ApplicableChecks int    `json:"applicable_checks"`
	CompletedChecks  int    `json:"completed_checks"`
}
type Evidence struct {
	Version int `json:"evidence_version"`
	Provider
	ProjectID string   `json:"project_id"`
	ReleaseID string   `json:"release_id"`
	AttemptID string   `json:"attempt_id"`
	Complete  bool     `json:"complete"`
	Root      string   `json:"root"`
	Commit    string   `json:"reviewed_commit_sha"`
	Declared  []string `json:"declared_files"`
	Files     []File   `json:"evaluated_files"`
	Reason    string   `json:"reason"`
	Guidance  string   `json:"guidance"`
	Focus     string   `json:"focus"`
	Actor     string   `json:"actor"`
	Score     float64  `json:"score"`
}

func (p Provider) Validate() error {
	if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Evaluator) == "" || strings.TrimSpace(p.EvaluatorVersion) == "" || strings.TrimSpace(p.PolicyVersion) == "" {
		return errors.New("missing provider/evaluator provenance")
	}
	switch p.Source {
	case "project", "user", "installed", "embedded", "bundled", "unknown":
	default:
		return errors.New("invalid provider source tier")
	}
	return nil
}
func Decode(raw string) (Evidence, error) {
	var e Evidence
	err := json.Unmarshal([]byte(raw), &e)
	return e, err
}
func validReviewRoot(root string) bool {
	return filepath.IsAbs(root) && filepath.Clean(root) == root
}

func (e Evidence) Validate(project, release string) error {
	if e.Version != Version1 {
		return fmt.Errorf("unsupported evidence version %d", e.Version)
	}
	if err := e.Provider.Validate(); err != nil {
		return err
	}
	if !e.Complete {
		return errors.New("incomplete code review evaluation")
	}
	if strings.TrimSpace(e.Reason) == "" {
		return errors.New("missing completion reason")
	}
	if e.ProjectID != project || e.ReleaseID != release || e.AttemptID == "" {
		return errors.New("code review scope/attempt mismatch")
	}
	if !validReviewRoot(e.Root) || !validHex(e.Commit, 40, 64) {
		return errors.New("missing or invalid review root/commit")
	}
	if math.IsNaN(e.Score) || math.IsInf(e.Score, 0) {
		return errors.New("invalid review score")
	}
	if len(e.Declared) == 0 || len(e.Declared) != len(e.Files) {
		return errors.New("partial or empty reviewed roster")
	}
	seen := make(map[string]bool)
	for i, f := range e.Files {
		if f.Path == "" || strings.HasPrefix(f.Path, "/") || path.Clean(f.Path) != f.Path || f.Path == "." || f.Path == ".." || strings.HasPrefix(f.Path, "../") || seen[f.Path] {
			return errors.New("invalid or duplicate evaluated file")
		}
		seen[f.Path] = true
		declared := e.Declared[i]
		if filepath.IsAbs(declared) {
			var err error
			declared, err = filepath.Rel(e.Root, declared)
			if err != nil {
				return err
			}
		}
		if path.Clean(filepath.ToSlash(declared)) != f.Path {
			return errors.New("replacement reviewed roster")
		}
		if f.Bytes < 0 || !validHex(f.SHA256, 64) || f.ApplicableChecks <= 0 || f.CompletedChecks != f.ApplicableChecks {
			return errors.New("incomplete file/check accounting")
		}
	}
	return nil
}
func validHex(s string, lengths ...int) bool {
	for _, n := range lengths {
		if len(s) == n {
			_, err := hex.DecodeString(s)
			return err == nil
		}
	}
	return false
}
func Hash(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func (e Evidence) VerifyCommit(ctx context.Context) error {
	head, err := Head(ctx, e.Root)
	if err != nil {
		return err
	}
	if head != e.Commit {
		return errors.New("reviewed commit changed")
	}
	if err := Clean(ctx, e.Root); err != nil {
		return err
	}
	var total int64
	for _, f := range e.Files {
		b, err := Blob(ctx, e.Root, e.Commit, f.Path)
		if err != nil {
			return err
		}
		total += int64(len(b))
		if total > MaxBytes() {
			return errors.New("commit roster exceeds review byte budget")
		}
		if int64(len(b)) != f.Bytes || Hash(b) != f.SHA256 {
			return errors.New("reviewed file does not match commit blob")
		}
	}
	finalHead, err := Head(ctx, e.Root)
	if err != nil {
		return err
	}
	if finalHead != e.Commit {
		return errors.New("reviewed commit changed before publication")
	}
	return Clean(ctx, e.Root)
}
