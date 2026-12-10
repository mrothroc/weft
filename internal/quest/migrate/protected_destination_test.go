package migrate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestQuestBackupReportProtectedDestination(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.db")
	seedSource(t, source)
	target := filepath.Join(root, "daemon.db")
	before := []byte("SQLite format 3\x00retained")
	if err := os.WriteFile(target, before, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "output")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "quest.db")
	if err := writeReportAtomic(missing, &Report{}); err == nil {
		t.Fatal("reserved report path admitted")
	}
	if err := vacuumInto(t.Context(), source, missing); err == nil {
		t.Fatal("reserved backup path admitted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("reserved output created", err)
	}
	for _, path := range []string{target, alias} {
		if err := writeReportAtomic(path, &Report{}); err == nil {
			t.Fatal("protected report destination admitted")
		}
		if err := vacuumInto(t.Context(), source, path); err == nil {
			t.Fatal("protected backup destination admitted")
		}
		after, err := os.ReadFile(target)
		if err != nil || string(after) != string(before) {
			t.Fatal("target changed", err)
		}
	}
}

func TestQuestDBDestinationBeforeOpen(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.db")
	seedSource(t, source)
	target := filepath.Join(root, "daemon.db")
	before := []byte("SQLite format 3\x00retained")
	if err := os.WriteFile(target, before, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{target, alias} {
		backup, report := filepath.Join(root, "backup"), filepath.Join(root, "report.json")
		_, err := Cutover(t.Context(), Options{SourceDBPath: source, QuestDBPath: path, BackupPath: backup, ReportPath: report})
		if err == nil {
			t.Fatal("foreign native destination admitted")
		}
		for _, output := range []string{backup, report} {
			if _, e := os.Stat(output); !os.IsNotExist(e) {
				t.Fatal("refusal followed an earlier creating effect", output, e)
			}
		}
		after, e := os.ReadFile(target)
		if e != nil || string(after) != string(before) {
			t.Fatal("foreign target changed", e)
		}
	}
}
