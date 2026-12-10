package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/storepaths"
)

func TestSkillProtectedDestination(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "daemon.db")
	before := []byte("SQLite format 3\x00retained")
	if err := os.WriteFile(target, before, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "skill.md")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	flag := skillGenerateCmd.Flags().Lookup("output")
	original := flag.Value.String()
	t.Cleanup(func() { _ = flag.Value.Set(original) })
	for _, path := range []string{target, alias} {
		if err := flag.Value.Set(path); err != nil {
			t.Fatal(err)
		}
		if err := skillGenerateCmd.RunE(skillGenerateCmd, nil); !errors.Is(err, storepaths.ErrProtectedDestination) {
			t.Fatal("protected skill destination admitted")
		}
		after, err := os.ReadFile(target)
		if err != nil || string(after) != string(before) {
			t.Fatal("skill changed protected target", err)
		}
	}
}
