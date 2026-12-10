package install

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

func TestAssetStatus(t *testing.T) {
	for _, scope := range []Scope{ScopeUser, ScopeProject} {
		t.Run(string(scope), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			ins := &claudeCodeInstaller{}
			ctx := AssetContext{Scope: scope, ProjectRoot: home, Merged: makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "fresh")}, nil)}
			body := "---\nname: a\ndescription: fresh\n---\n# original\n"
			reader := func(string, string) ([]byte, error) { return []byte(body), nil }
			check := func(wantState, wantKind string) *AssetStatus {
				t.Helper()
				got, err := InspectClaudeCodeAssets(ctx, reader)
				if err != nil {
					t.Fatal(err)
				}
				if got.State != wantState {
					t.Fatalf("state=%s, want %s", got.State, wantState)
				}
				if wantKind != "" {
					found := false
					for _, f := range got.Findings {
						if f.Kind == wantKind {
							found = true
						}
					}
					if !found {
						t.Fatalf("missing %s finding: %+v", wantKind, got)
					}
				}
				return got
			}
			check(AssetStateIndexAbsent, "")
			indexPath, _ := ins.ManagedIndexPath(ctx)
			if err := writeManagedIndex(indexPath, &ManagedIndex{}); err != nil {
				t.Fatal(err)
			}
			check(AssetStateEmptyIndex, "")
			apply := func() {
				t.Helper()
				p, e := ins.PlanAssets(ctx, reader)
				if e != nil {
					t.Fatal(e)
				}
				if e = ins.ApplyAssets(p); e != nil {
					t.Fatal(e)
				}
			}
			apply()
			check(AssetStateInSync, "")
			body += "\nsource changed\n"
			check(AssetStateChangesRequired, "STALE")
			apply()
			check(AssetStateInSync, "")
			path := claudeSkillFile(home, "a")
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, []byte("user edit"), 0o644); err != nil {
				t.Fatal(err)
			}
			check(AssetStateChangesRequired, "DRIFT")
			p, err := ins.PlanAssets(ctx, reader)
			if err != nil {
				t.Fatal(err)
			}
			onboarded, err := HasManagedAssets(ins, ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !p.IsEmpty() || !onboarded {
				t.Fatal("positive control must be empty plan and onboarded despite drift")
			}
			body += "another source change"
			check(AssetStateChangesRequired, "DRIFT")
			saved := ctx.Merged
			ctx.Merged = makeMerged(nil, nil)
			check(AssetStateChangesRequired, "DRIFT")
			ctx.Merged = saved
			//nolint:gosec // G703: path is built from this test's own t.TempDir() fixture root, not user input.
			if err = os.WriteFile(path, original, 0o644); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(path); err != nil {
				t.Fatal(err)
			}
			check(AssetStateChangesRequired, "MISSING")
			apply()
			for _, name := range []string{"legacy.md", "personal/SKILL.md"} {
				p := filepath.Join(home, ".claude", "skills", name)
				if err = os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(p, []byte("personal"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got := check(AssetStateInSync, "UNMANAGED")
			if len(got.Findings) != 2 {
				t.Fatalf("unmanaged: %+v", got.Findings)
			}
			ctx.Merged = makeMerged(nil, nil)
			check(AssetStateChangesRequired, "OBSOLETE")
			ctx.Merged = saved
			ctx.Merged.Skills = append(ctx.Merged.Skills, skill("p", "b", "b", "b", "new"))
			check(AssetStateChangesRequired, "NEW")
			path = claudeSkillFile(home, "b")
			if err = os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, []byte("mine"), 0o644); err != nil {
				t.Fatal(err)
			}
			check(AssetStateChangesRequired, "CONFLICT")
		})
	}
}

func TestAssetStatusIndexErrors(t *testing.T) {
	for _, body := range []string{"{", `{"schema_version":999}`} {
		t.Run(body, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			ctx := AssetContext{Scope: ScopeUser, Merged: makeMerged(nil, nil)}
			ins := &claudeCodeInstaller{}
			path, _ := ins.ManagedIndexPath(ctx)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := InspectClaudeCodeAssets(ctx, nil); err == nil {
				t.Fatal("invalid index accepted")
			}
		})
	}
}

func TestAssetStatusMissingIndexInExistingDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := AssetContext{Scope: ScopeUser, Merged: makeMerged(nil, nil)}
	r, err := InspectClaudeCodeAssets(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != AssetStateIndexAbsent {
		t.Fatalf("state=%s want %s", r.State, AssetStateIndexAbsent)
	}
	idx, err := readManagedIndex(filepath.Join(home, ".claude", ".weft-managed-index.json"))
	if err != nil || len(idx.Entries) != 0 {
		t.Fatalf("first-install compatibility: %+v %v", idx, err)
	}
}

// TestInspectClaudeCodeAssetsIndexNeverNilWithoutError pins the cross-package
// invariant that install.AssetStatus.Index is non-nil on every status returned
// with a nil error. printAssetStatus (internal/cli) dereferences it without a
// nil check; this test is the enforcement the type does not carry. It drives
// the real entry point InspectClaudeCodeAssets, not readManagedIndexPresence.
func TestInspectClaudeCodeAssetsIndexNeverNilWithoutError(t *testing.T) {
	t.Run("absent_index_file", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		ctx := AssetContext{Scope: ScopeUser, Merged: makeMerged(nil, nil)}
		r, err := InspectClaudeCodeAssets(ctx, nil)
		if err != nil {
			t.Fatalf("absent arm: err=%v want nil", err)
		}
		if r == nil {
			t.Fatalf("absent arm: status=nil want non-nil")
		}
		if r.Index == nil {
			t.Fatalf("absent arm: status.Index=nil want non-nil")
		}
		if r.State != AssetStateIndexAbsent {
			t.Fatalf("absent arm: state=%s want %s", r.State, AssetStateIndexAbsent)
		}
	})

	t.Run("present_empty_index", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		ctx := AssetContext{Scope: ScopeUser, Merged: makeMerged(nil, nil)}
		ins := &claudeCodeInstaller{}
		path, err := ins.ManagedIndexPath(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeManagedIndex(path, &ManagedIndex{}); err != nil {
			t.Fatal(err)
		}
		r, err := InspectClaudeCodeAssets(ctx, nil)
		if err != nil {
			t.Fatalf("empty arm: err=%v want nil", err)
		}
		if r == nil {
			t.Fatalf("empty arm: status=nil want non-nil")
		}
		if r.Index == nil {
			t.Fatalf("empty arm: status.Index=nil want non-nil")
		}
		if r.State != AssetStateEmptyIndex {
			t.Fatalf("empty arm: state=%s want %s", r.State, AssetStateEmptyIndex)
		}
	})

	t.Run("malformed_index_json", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		ctx := AssetContext{Scope: ScopeUser, Merged: makeMerged(nil, nil)}
		ins := &claudeCodeInstaller{}
		path, err := ins.ManagedIndexPath(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := InspectClaudeCodeAssets(ctx, nil)
		if err == nil {
			t.Fatalf("malformed arm: err=nil want non-nil (status=%+v)", r)
		}
		if r != nil {
			t.Fatalf("malformed arm: status=%+v want nil so no caller can deref a nil Index", r)
		}
	})
}

func TestAssetStatusReadErrorsAndSupportedClasses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}
	ctx := AssetContext{Scope: ScopeUser, Merged: makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "fresh")}, nil)}
	reader := func(string, string) ([]byte, error) { return []byte("# source"), nil }
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	if err = ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}
	broken := func(string, string) ([]byte, error) { return nil, os.ErrPermission }
	if _, err = InspectClaudeCodeAssets(ctx, broken); err == nil {
		t.Fatal("source read failure accepted")
	}
	path, _ := ins.ManagedIndexPath(ctx)
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err = InspectClaudeCodeAssets(ctx, reader); err == nil {
		t.Fatal("unreadable index accepted")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	ctx.Merged.SlashCommands = []assets.MergedSlashCommand{{SourcePlugin: "p", SourceID: "cmd", Command: "cmd", Path: "cmd.md"}}
	plan, err = ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Skipped) != 0 {
		t.Fatalf("Claude Code unexpectedly skips supported classes: %+v", plan.Skipped)
	}
	found := false
	for _, w := range plan.Writes {
		if w.Entry.AssetType == AssetTypeSlashCommand {
			found = true
		}
	}
	if !found {
		t.Fatal("slash-command positive control missing")
	}
}
