// Package storepaths resolves the on-disk locations of weft's local
// bounded-context SQLite stores from a single shared base directory.
//
// Local storage is partitioned one SQLite DB per bounded context, each with its
// own schema and migration lineage:
//
//   - sdlc.db   — the weft-local plugin's SDLC/project store (tasks/releases/…)
//   - quest.db  — the core focus-tracking store (quests/strands/quest_journal)
//   - daemon.db — the core daemon/escalation store
//
// They are NOT one universal database. WEFT_DB (and the --db flag) designate the
// SDLC/PROJECT store path specifically; the quest store is a SIBLING resolved
// relative to that path's base directory — never the same file. This package
// consolidates that base-dir resolution so the CLI (package cli,
// internal/cli/root.go) and the composition root (package app, internal/app)
// share one implementation and cannot drift.
//
// The daemon store (daemon.db) is intentionally NOT resolved through
// ForProjectStore: its authoritative on-disk location is the plugin-side writer
// (plugins/weft-local/pluginserver), which keys off the project root, so the
// host read path must match that (see internal/app/app_executors.go). This
// package still exports DaemonDBFileName so both sides name the file identically.
// Aligning the daemon store on the WEFT_DB base dir is a separate plugin-side
// follow-up.
//
// This package depends only on the standard library so it can be imported from
// both packages without an import cycle.
package storepaths

import (
	"errors"
	"os"
	"path/filepath"
)

// Bounded-context store file names. These live beside each other in the shared
// base directory (typically <projectRoot>/.weft). Callers should reference these
// constants rather than hard-coding the strings.
const (
	// DirName is the project-local weft directory that holds the context stores
	// when no explicit DB path is given.
	DirName = ".weft"
	// ProjectDBFileName is the default file name of the weft-local SDLC/project
	// store. WEFT_DB / --db override the full path; this name is only used to
	// build the default when neither is set.
	ProjectDBFileName = "sdlc.db"
	// LegacyProjectDBFileName is the historic single-store basename.
	LegacyProjectDBFileName = "weft.db"
	// QuestDBFileName is the file name of the core interactive-quest store.
	QuestDBFileName = "quest.db"
	// DaemonDBFileName is the file name of the core daemon/escalation store.
	// It is exported so the host read path and the plugin-side writer name the
	// file identically; its containing directory is the project root's .weft (see
	// the package doc), not necessarily the WEFT_DB base dir.
	DaemonDBFileName = "daemon.db"
)

// LegacyProjectDBMayExist reports whether the legacy sibling of canonicalDB,
// its SQLite companions, or pending archival recovery needs inspection.
// Only confirmed absence skips inspection.
func LegacyProjectDBMayExist(canonicalDB string) bool {
	dir := filepath.Dir(canonicalDB)
	for _, name := range [...]string{LegacyProjectDBFileName, LegacyProjectDBFileName + "-wal",
		LegacyProjectDBFileName + "-shm", LegacyProjectDBFileName + "-journal", PendingProjectArchive} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// Paths resolves the bounded-context store locations for one project context
// off a single base directory. Construct it with ForProjectStore.
type Paths struct {
	// projectDBPath is the explicit SDLC/project store path (WEFT_DB / --db) when
	// the operator set one; empty otherwise.
	projectDBPath string
	// baseDir is the directory all context stores resolve into. Empty when there
	// is no resolvable project context.
	baseDir string
}

// ForProjectStore builds the store-path resolver for a project context.
//
// effectiveProjectDBPath is the effective SDLC/project store path — the value of
// WEFT_DB or --db when set (it may point outside projectRoot). projectRoot is
// the operator's project/checkout root, used to derive the default base dir when
// no explicit DB path is set.
//
// Base-dir resolution (mirrors the CLI's dbPath() precedence: WEFT_DB before the
// project-root default):
//
//   - effectiveProjectDBPath set -> base dir is its containing directory, so the
//     quest and daemon stores are siblings of the explicit DB (honoring WEFT_DB).
//   - else projectRoot set       -> base dir is <projectRoot>/.weft.
//   - else                       -> base dir is empty; the context-store
//     accessors return "" so callers can skip registration.
func ForProjectStore(effectiveProjectDBPath, projectRoot string) Paths {
	switch {
	case effectiveProjectDBPath != "":
		return Paths{
			projectDBPath: effectiveProjectDBPath,
			baseDir:       filepath.Dir(effectiveProjectDBPath),
		}
	case projectRoot != "":
		return Paths{baseDir: filepath.Join(projectRoot, DirName)}
	default:
		return Paths{}
	}
}

// BaseDir returns the directory the context stores resolve into, or "" when no
// project context is resolvable.
func (p Paths) BaseDir() string { return p.baseDir }

// ProjectDB returns the SDLC/project store path: the explicit WEFT_DB / --db
// path verbatim when one was given, otherwise <base>/sdlc.db. Returns "" when no
// project context is resolvable.
func (p Paths) ProjectDB() string {
	if p.projectDBPath != "" {
		return p.projectDBPath
	}
	if p.baseDir == "" {
		return ""
	}
	return filepath.Join(p.baseDir, ProjectDBFileName)
}

// QuestDB returns the core quest store path (<base>/quest.db), a sibling of the
// project store. Returns "" when no project context is resolvable.
func (p Paths) QuestDB() string { return p.contextDB(QuestDBFileName) }

func (p Paths) contextDB(fileName string) string {
	if p.baseDir == "" {
		return ""
	}
	return filepath.Join(p.baseDir, fileName)
}
