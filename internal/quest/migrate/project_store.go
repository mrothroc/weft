package migrate

import (
	"path/filepath"
	"time"

	"wefthq.dev/weft/internal/storepaths"
)

// ProjectStoreMethod is the private storage-owner method used by quest-migrate.
const ProjectStoreMethod = "legacy_store_migration"

// Project-store teardown errors retain the completed or partial result on the wire.
const (
	ProjectStoreFinishErrorKind = "maintenance_finish_failed"
	ProjectStoreResultDetail    = "project_store_result"
)

// ProjectStoreRequest selects a mode. The provider derives every path itself.
type ProjectStoreRequest struct {
	Operation      string `json:"operation"`
	ConfirmPreview string `json:"confirm_preview,omitempty"`
}

// ProjectStoreResult carries the operator-visible state even after a partial
// cutover. Paths for artifacts are populated only after they are observed.
type ProjectStoreResult struct {
	ArchiveOnly      bool               `json:"archive_only,omitempty"`
	PreviewID        string             `json:"preview_id,omitempty"`
	Comparison       []StoreEvidence    `json:"comparison,omitempty"`
	RecoveryDir      string             `json:"recovery_dir,omitempty"`
	PendingPath      string             `json:"pending_path,omitempty"`
	Advice           string             `json:"advice,omitempty"`
	Status           string             `json:"status"`
	DryRun           bool               `json:"dry_run"`
	SourceDB         string             `json:"source_db"`
	SDLCDB           string             `json:"sdlc_db"`
	QuestDB          string             `json:"quest_db"`
	SourceVersion    int                `json:"source_version,omitempty"`
	CanonicalVersion int                `json:"canonical_version,omitempty"`
	CanonicalStatus  string             `json:"canonical_status,omitempty"`
	QuestStatus      string             `json:"quest_status,omitempty"`
	BackupDB         string             `json:"backup_db,omitempty"`
	ReportPath       string             `json:"report_path,omitempty"`
	ArchiveDir       string             `json:"archive_dir,omitempty"`
	StagingDir       string             `json:"staging_dir,omitempty"`
	Error            *ProjectStoreError `json:"error,omitempty"`
}

type ProjectStoreError struct {
	Kind       string `json:"kind"`
	Message    string `json:"message"`
	NextAction string `json:"next_action"`
}

func NewProjectStoreResult(root string, dryRun bool) ProjectStoreResult {
	result := ProjectStoreResult{DryRun: dryRun}
	if root != "" {
		paths := storepaths.ForProjectStore("", root)
		result.SourceDB = filepath.Join(paths.BaseDir(), storepaths.LegacyProjectDBFileName)
		result.SDLCDB = paths.ProjectDB()
		result.QuestDB = paths.QuestDB()
	}
	return result
}

func (r *ProjectStoreResult) Refuse(kind, message, nextAction string) {
	r.Status = "refused"
	r.Error = &ProjectStoreError{Kind: kind, Message: message, NextAction: nextAction}
}

// StoreEvidence describes a database and the files in its SQLite family.
type StoreEvidence struct {
	Path   string               `json:"path"`
	Status string               `json:"status"`
	Error  string               `json:"error,omitempty"`
	Files  []StoreFileEvidence  `json:"files,omitempty"`
	Tables []StoreTableEvidence `json:"tables,omitempty"`
}

type StoreFileEvidence struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	SHA256   string    `json:"sha256"`
	Identity string    `json:"identity"`
}

type StoreTableEvidence struct {
	Name    string     `json:"name"`
	Count   int64      `json:"count"`
	Created *time.Time `json:"latest_created,omitempty"`
	Updated *time.Time `json:"latest_updated,omitempty"`
}
