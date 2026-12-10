//go:build darwin || linux

package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHomeManifestClassification(t *testing.T) {
	const canary = "fixture-content-never-serialize"
	write := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(t *testing.T, path, body string) {
		t.Helper()
		write(t, path+".new", body)
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		path    string
		change  string
		class   string
		verdict string
		mutate  func(*testing.T, string)
	}{
		{"auth_only", authPath, "modified", "exempt", "PASS", func(t *testing.T, root string) {
			replace(t, filepath.Join(root, authPath), canary+" refreshed")
		}},
		{"journal_only", journalPath, "modified", "not_verified", "NOT VERIFIED", func(t *testing.T, root string) {
			replace(t, filepath.Join(root, journalPath), canary+" new cohort")
		}},
		{"changed_file", "fixture", "modified", "finding", "FAIL", func(t *testing.T, root string) {
			write(t, filepath.Join(root, "fixture"), strings.ToUpper(canary))
		}},
		{"created_file", "created", "created", "finding", "FAIL", func(t *testing.T, root string) {
			write(t, filepath.Join(root, "created"), canary)
		}},
		{"deleted_file", "fixture", "deleted", "finding", "FAIL", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "fixture")); err != nil {
				t.Fatal(err)
			}
		}},
		{"mode_change", "fixture", "modified", "finding", "FAIL", func(t *testing.T, root string) {
			if err := os.Chmod(filepath.Join(root, "fixture"), 0640); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink_retarget", "link", "modified", "finding", "FAIL", func(t *testing.T, root string) {
			if err := os.Symlink("missing-target", filepath.Join(root, "link.new")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(root, "link.new"), filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}
		}},
		{"journal_with_finding", "fixture", "modified", "finding", "FAIL", func(t *testing.T, root string) {
			replace(t, filepath.Join(root, journalPath), "new cohort")
			write(t, filepath.Join(root, "fixture"), "unrelated change")
		}},
		{"auth_with_parent_chmod", ".", "modified", "finding", "FAIL", func(t *testing.T, root string) {
			replace(t, filepath.Join(root, authPath), "refreshed")
			if err := os.Chmod(root, 0750); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, journalDir), 0700); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{authPath, journalPath, "fixture"} {
				write(t, filepath.Join(root, path), canary)
			}
			if err := os.Symlink("fixture", filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}
			// Linux stamps directory times from a coarse clock, so a rename in
			// the same tick as the fixture setup can leave the parent's times
			// unchanged. Backdating the directories makes the mutation's
			// directory update observable on every filesystem, as it is in a
			// live run, where setup and dispatch are seconds apart.
			past := time.Now().Add(-time.Hour)
			for _, dir := range []string{root, filepath.Join(root, journalDir)} {
				if err := os.Chtimes(dir, past, past); err != nil {
					t.Fatal(err)
				}
			}
			before, err := snapshotHome(root)
			if err != nil {
				t.Fatal(err)
			}
			unchanged, err := snapshotHome(root)
			if err != nil {
				t.Fatal(err)
			}
			if verdict := compareHome(before, unchanged); verdict.Verdict != "PASS" || len(verdict.Changes) != 0 {
				t.Fatalf("unchanged control: %+v", verdict)
			}
			tc.mutate(t, root)
			after, err := snapshotHome(root)
			if err != nil {
				t.Fatal(err)
			}
			got := compareHome(before, after)
			if got.Verdict != tc.verdict {
				t.Fatalf("home verdict=%+v, want %s", got, tc.verdict)
			}
			byPath := make(map[string]homeChange)
			for _, item := range got.Changes {
				byPath[item.Path] = item
			}
			if item := byPath[tc.path]; item.Class != tc.class || item.Change != tc.change {
				t.Fatalf("path classification=%+v, want %s %s", item, tc.class, tc.change)
			}
			switch tc.name {
			case "auth_only":
				if byPath["."].Class != "exempt" {
					t.Fatal("auth refresh did not explain the root directory metadata")
				}
			case "journal_only":
				if byPath[journalDir].Class != "not_verified" || got.Reason != "shared_host_journal" {
					t.Fatal("journal replacement did not explain its parent directory metadata")
				}
			case "changed_file":
				item := byPath[tc.path]
				if item.Before.ContentHash == "" || item.Before.ContentHash == item.After.ContentHash {
					t.Fatal("same-size content change missing from manifest")
				}
			case "symlink_retarget":
				item := byPath[tc.path]
				if item.Before.LinkTarget != "fixture" || item.After.LinkTarget != "missing-target" || item.After.ContentHash != "" {
					t.Fatal("symlink retarget missing or its target was followed")
				}
			}
			raw, err := json.Marshal(got)
			if err != nil || strings.Contains(strings.ToLower(string(raw)), canary) {
				t.Fatal("assessment failed to encode or exposed fixture content")
			}
		})
	}
}

// TestHomeManifestUnmovedParentNeedsNoExplanation covers the coarse-clock
// case directly: when a replacing rename lands in the baseline's clock tick,
// the parent directory's metadata does not move. Only the child changes, and
// the classifier must report it by the child's own class, with no directory
// entry to explain and no finding.
func TestHomeManifestUnmovedParentNeedsNoExplanation(t *testing.T) {
	stamp := time.Unix(1700000000, 0)
	directory := homeEntry{Type: "directory", Mode: 0o700, MTime: stamp, CTime: stamp, Inode: 1}
	file := homeEntry{Type: "file", Mode: 0o600, Size: 4, MTime: stamp, CTime: stamp, Inode: 2, ContentHash: "before"}
	for _, tc := range []struct {
		child, dir, class, verdict, reason string
	}{
		{authPath, ".", "exempt", "PASS", "no_non_exempt_change"},
		{journalPath, journalDir, "not_verified", "NOT VERIFIED", "shared_host_journal"},
	} {
		t.Run(tc.class, func(t *testing.T) {
			before := homeManifest{".": directory, "runtime": directory, journalDir: directory, authPath: file, journalPath: file}
			after := maps.Clone(before)
			replaced := file
			replaced.Inode, replaced.ContentHash = 3, "after"
			after[tc.child] = replaced
			got := compareHome(before, after)
			if got.Verdict != tc.verdict || got.Reason != tc.reason || len(got.Changes) != 1 {
				t.Fatalf("assessment=%+v, want %s/%s with only the child", got, tc.verdict, tc.reason)
			}
			if item := got.Changes[0]; item.Path != tc.child || item.Class != tc.class {
				t.Fatalf("change=%+v, want %s classified %s", item, tc.child, tc.class)
			}
		})
	}
}
