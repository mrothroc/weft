package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestDefault(t *testing.T) {
	cfg := Default()
	if cfg.ExportEnabled {
		t.Error("default ExportEnabled should be false")
	}
	if cfg.Process != "" {
		t.Errorf("default Process = %q, want empty", cfg.Process)
	}
}

func TestLoad_MissingFile(t *testing.T) {
	// Load from a directory with no config file should return defaults.
	tmpDir := t.TempDir()
	cfg, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load from empty dir: %v", err)
	}
	if cfg.ExportEnabled {
		t.Error("expected ExportEnabled=false from missing file")
	}
}

func TestLoad_ExistingFile(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	data := []byte(`{"export.enabled": true}`)
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.ExportEnabled {
		t.Error("expected ExportEnabled=true from config file")
	}
}

func TestWriteKeyAndLoad_Roundtrip(t *testing.T) {
	tmpDir := t.TempDir()

	if err := WriteKey(tmpDir, "export.enabled", true); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	loaded, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load after WriteKey: %v", err)
	}
	if !loaded.ExportEnabled {
		t.Error("expected ExportEnabled=true after roundtrip")
	}
}

// TestWriteKey_PrunesPluginEntriesWithNoEnabledComponents is a regression for the
// write-path/read-path disagreement where Validate requires at least one enabled
// component per plugin entry (see Validate) but no writer enforced it. A
// PluginConfig with no enabled components (all-false, empty, or nil) is
// semantically identical to no entry at all — activation is driven solely by the
// true-valued set (EnabledComponents / ActivateFromConfig), which ignores false
// components entirely — so persisting one carries no information yet makes the
// NEXT Load fail Validate. `weft config set plugins.<p>.<c> false` on a
// single-component entry is the documented way a user reaches this state, so weft
// could be made to refuse to start with a documented command. WriteKey must prune
// such entries; entries with at least one enabled component are preserved.
func TestWriteKey_PrunesPluginEntriesWithNoEnabledComponents(t *testing.T) {
	tmpDir := t.TempDir()

	plugins := map[string]PluginConfig{
		"all-false": {"gates": false},                // no enabled component -> prune
		"empty":     {},                              // no enabled component -> prune
		"nil-entry": nil,                             // no enabled component -> prune
		"mixed":     {"gates": true, "tools": false}, // has an enabled component -> keep
	}
	if err := WriteKey(tmpDir, "plugins", plugins); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	// The decisive assertion: the next Load must NOT error. An unpruned all-false
	// entry fails Validate, which is exactly the bug.
	loaded, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load after WriteKey must not error, got: %v", err)
	}

	for _, name := range []string{"all-false", "empty", "nil-entry"} {
		if _, ok := loaded.Plugins[name]; ok {
			t.Errorf("plugin entry %q has no enabled components and should have been pruned by WriteKey; got %#v", name, loaded.Plugins[name])
		}
	}
	mixed, ok := loaded.Plugins["mixed"]
	if !ok {
		t.Fatal("plugin entry \"mixed\" has an enabled component and must be preserved")
	}
	if !mixed["gates"] {
		t.Error("mixed[\"gates\"] should remain enabled after WriteKey")
	}
}

func TestWriteKey_CreatesDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	// The .weft directory does not exist yet.
	if err := WriteKey(tmpDir, "process", ""); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	// Verify the directory and file were created.
	path := filepath.Join(tmpDir, ".weft", "config.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("config file not created: %v", err)
	}
	if info.IsDir() {
		t.Fatal("expected file, got directory")
	}
}

func TestWriteKey_FileContent(t *testing.T) {
	tmpDir := t.TempDir()
	if err := WriteKey(tmpDir, "export.enabled", false); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(tmpDir, ".weft", "config.json"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	// Should be valid JSON with indent and trailing newline.
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("saved content is not valid JSON: %v", err)
	}
	expected := map[string]any{
		"export.enabled": false,
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("file content = %#v, want %#v", got, expected)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatalf("saved content must end with a newline: %q", data)
	}
}

func TestLoad_InvalidJSON(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(tmpDir)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestLoad_InvalidProcessType(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"process": true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(tmpDir)
	if err == nil {
		t.Fatal("expected validation error for boolean process")
	}

	var validationErr *ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("expected ValidationError, got %T: %v", err, err)
	}
	if validationErr.Path == "" {
		t.Fatal("validation error should include config path")
	}
	if len(validationErr.Issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(validationErr.Issues))
	}
	if validationErr.Issues[0].Field != "process" {
		t.Fatalf("issue field = %q, want process", validationErr.Issues[0].Field)
	}
	if !strings.Contains(validationErr.Issues[0].Message, "expected string") {
		t.Fatalf("issue message = %q, want expected string", validationErr.Issues[0].Message)
	}
}

func TestValidateProcessName_RejectsBooleanString(t *testing.T) {
	err := ValidateProcessName("true")
	if err == nil {
		t.Fatal("expected boolean-like process value to be rejected")
	}
	if !strings.Contains(err.Error(), "expected a process name") {
		t.Fatalf("error = %q, want process guidance", err.Error())
	}
}

func TestKeys(t *testing.T) {
	keys := Keys()
	if len(keys) != 7 {
		t.Fatalf("expected 7 keys, got %d: %v", len(keys), keys)
	}
	expected := []string{"export.enabled", "install.auto_sync_disabled", "managed.commit_identity", "plugins", "plugins_disabled", "process", "review_roots"}
	for i, want := range expected {
		if keys[i] != want {
			t.Errorf("Keys()[%d] = %q, want %q", i, keys[i], want)
		}
	}
}

func setTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestResolve_ProjectScope(t *testing.T) {
	// When a project config exists, Resolve returns ScopeProject. Isolate HOME
	// so the resolution is deterministic regardless of the developer's real
	// ~/.weft.
	setTestHome(t)
	projectDir := t.TempDir()
	if err := WriteKey(projectDir, "process", ""); err != nil {
		t.Fatal(err)
	}

	resolved, err := Resolve(projectDir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Scope != ScopeProject {
		t.Errorf("Scope = %q, want %q", resolved.Scope, ScopeProject)
	}
	if resolved.ProjectRoot == "" {
		t.Error("ProjectRoot should be set for project scope")
	}
	if resolved.ConfigPath == "" {
		t.Error("ConfigPath should be set")
	}
}

func TestResolve_UserScope_NoProjectConfig(t *testing.T) {
	// When project root has no .weft/config.json, falls back to user scope.
	home := setTestHome(t)
	if err := WriteKey(home, "export.enabled", true); err != nil {
		t.Fatalf("WriteKey(user): %v", err)
	}
	projectDir := t.TempDir() // no .weft/ dir

	resolved, err := Resolve(projectDir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Scope != ScopeUser {
		t.Errorf("Scope = %q, want %q", resolved.Scope, ScopeUser)
	}
	if resolved.ProjectRoot != "" {
		t.Errorf("ProjectRoot = %q, want empty for user scope", resolved.ProjectRoot)
	}
	if got := resolved.KeySources["export.enabled"]; got != ScopeUser {
		t.Errorf("KeySources[export.enabled] = %q, want %q", got, ScopeUser)
	}
}

func TestResolve_UserScope_EmptyRoot(t *testing.T) {
	setTestHome(t)
	resolved, err := Resolve("")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Scope != ScopeUser {
		t.Errorf("Scope = %q, want %q", resolved.Scope, ScopeUser)
	}
}

func TestResolve_UserScope_DotRoot(t *testing.T) {
	setTestHome(t)
	resolved, err := Resolve(".")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Scope != ScopeUser {
		t.Errorf("Scope = %q, want %q", resolved.Scope, ScopeUser)
	}
}

type genericKeyTestCase struct {
	key          string
	userValue    any
	projectValue any
	zeroValue    any
}

func genericKeyTestCases(t *testing.T) []genericKeyTestCase {
	t.Helper()
	return []genericKeyTestCase{
		{
			key:          "export.enabled",
			userValue:    false,
			projectValue: true,
			zeroValue:    false,
		},
		{
			key:          "install.auto_sync_disabled",
			userValue:    false,
			projectValue: true,
			zeroValue:    false,
		},
		{
			key:          CommitIdentityKey,
			userValue:    "User <user@example.invalid>",
			projectValue: "Project <project@example.invalid>",
			zeroValue:    DefaultCommitIdentity().String(),
		},
		{
			key: "plugins",
			userValue: map[string]PluginConfig{
				"user-plugin": {"gates": true},
			},
			projectValue: map[string]PluginConfig{
				"project-plugin": {"storage": true},
			},
			zeroValue: map[string]PluginConfig{},
		},
		{
			key:          "plugins_disabled",
			userValue:    []string{"user-plugin"},
			projectValue: []string{"project-plugin"},
			zeroValue:    []string{},
		},
		{
			key:          "process",
			userValue:    "software-engineering",
			projectValue: "design-lifecycle",
			zeroValue:    "",
		},
		{
			key:          "review_roots",
			userValue:    []string{filepath.Join(t.TempDir(), "user-review-root")},
			projectValue: []string{filepath.Join(t.TempDir(), "project-review-root")},
			zeroValue:    []string{},
		},
	}
}

func resolvedKeyValue(cfg *Config, key string) any {
	switch key {
	case "export.enabled":
		return cfg.ExportEnabled
	case "install.auto_sync_disabled":
		return cfg.AutoSyncDisabled
	case "plugins":
		return cfg.Plugins
	case "plugins_disabled":
		return cfg.PluginsDisabled
	case CommitIdentityKey:
		return cfg.CommitIdentity.String()
	case "process":
		return cfg.Process
	case "review_roots":
		return cfg.ReviewRoots
	default:
		panic("unhandled generic config key: " + key)
	}
}

func TestResolve_UserTierKeyHonoredInsideProject(t *testing.T) {
	for _, tt := range genericKeyTestCases(t) {
		t.Run(tt.key, func(t *testing.T) {
			home := setTestHome(t)
			project := t.TempDir()
			writeRawConfigFixture(t, project, map[string]any{})
			if err := WriteKey(home, tt.key, tt.projectValue); err != nil {
				t.Fatalf("WriteKey(user, %q): %v", tt.key, err)
			}

			resolved, err := Resolve(project)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got := resolvedKeyValue(resolved.Config, tt.key); !reflect.DeepEqual(got, tt.projectValue) {
				t.Fatalf("%s = %#v, want inherited user value %#v", tt.key, got, tt.projectValue)
			}
			if got := resolved.KeySources[tt.key]; got != ScopeUser {
				t.Fatalf("KeySources[%q] = %q, want %q", tt.key, got, ScopeUser)
			}
		})
	}
}

// assertProjectValueWins writes userValue at the user tier and projectValue at
// the project tier — both through the production writer, so the assertion
// covers the write path's presence handling as well as the merge — and requires
// the resolved value to be the project's.
func assertProjectValueWins(t *testing.T, key string, userValue, projectValue any) {
	t.Helper()
	home := setTestHome(t)
	project := t.TempDir()
	if err := WriteKey(home, key, userValue); err != nil {
		t.Fatalf("WriteKey(user, %q): %v", key, err)
	}
	if err := WriteKey(project, key, projectValue); err != nil {
		t.Fatalf("WriteKey(project, %q): %v", key, err)
	}

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := resolvedKeyValue(resolved.Config, key); !reflect.DeepEqual(got, projectValue) {
		t.Fatalf("%s = %#v, want project value %#v", key, got, projectValue)
	}
	if got := resolved.KeySources[key]; got != ScopeProject {
		t.Fatalf("KeySources[%q] = %q, want %q", key, got, ScopeProject)
	}
}

func TestResolve_ProjectOverridesUserPerKey(t *testing.T) {
	for _, tt := range genericKeyTestCases(t) {
		t.Run(tt.key, func(t *testing.T) {
			assertProjectValueWins(t, tt.key, tt.userValue, tt.projectValue)
		})
	}
}

// TestResolve_ProjectExplicitZeroBeatsUserNonZero is the case a value-based
// (rather than presence-based) merge cannot express: the project tier states the
// ZERO value while the user tier states a non-zero one. It goes through WriteKey
// deliberately, because the failure mode being guarded against is a write path
// that cannot record "explicitly set to zero" and therefore drops the key.
func TestResolve_ProjectExplicitZeroBeatsUserNonZero(t *testing.T) {
	for _, tt := range genericKeyTestCases(t) {
		t.Run(tt.key, func(t *testing.T) {
			assertProjectValueWins(t, tt.key, tt.projectValue, tt.zeroValue)
		})
	}
}

func TestResolve_PluginsMergedWholeNotDeep(t *testing.T) {
	home := setTestHome(t)
	project := t.TempDir()
	if err := WriteKey(home, "plugins", map[string]PluginConfig{
		"a": {"gates": true},
	}); err != nil {
		t.Fatalf("WriteKey(user): %v", err)
	}
	if err := WriteKey(project, "plugins", map[string]PluginConfig{
		"b": {"gates": true},
	}); err != nil {
		t.Fatalf("WriteKey(project): %v", err)
	}

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, ok := resolved.Plugins["a"]; ok {
		t.Fatalf("user plugin a leaked through a project plugins override: %#v", resolved.Plugins)
	}
	if got := resolved.Plugins["b"]; !reflect.DeepEqual(got, PluginConfig{"gates": true}) {
		t.Fatalf("project plugin b = %#v, want gates enabled", got)
	}
	if len(resolved.Plugins) != 1 {
		t.Fatalf("resolved plugins = %#v, want only project plugin b", resolved.Plugins)
	}
}

func TestResolve_ExplicitEmptyProjectReviewRootsDoesNotInherit(t *testing.T) {
	home := setTestHome(t)
	project := t.TempDir()
	if err := WriteKey(home, "review_roots", []string{filepath.Join(t.TempDir(), "user-root")}); err != nil {
		t.Fatalf("WriteKey(user): %v", err)
	}
	// Unlike the old len()==0 special case, an explicitly empty project list
	// is a real override and must not inherit the user's review roots.
	if err := WriteKey(project, "review_roots", []string{}); err != nil {
		t.Fatalf("WriteKey(project): %v", err)
	}

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.ReviewRoots == nil || len(resolved.ReviewRoots) != 0 {
		t.Fatalf("ReviewRoots = %#v, want explicit empty project list", resolved.ReviewRoots)
	}
}

func TestResolve_InvalidUserConfigFailsWithUserPath(t *testing.T) {
	home := setTestHome(t)
	project := t.TempDir()
	writeRawConfigFixture(t, home, map[string]any{"process": "true"})
	writeRawConfigFixture(t, project, map[string]any{"process": "software-engineering"})

	_, err := Resolve(project)
	if err == nil {
		t.Fatal("Resolve succeeded with an invalid user tier")
	}
	userPath := filepath.Join(home, ".weft", configFileName)
	projectPath := filepath.Join(project, ".weft", configFileName)
	if !strings.Contains(err.Error(), userPath) {
		t.Fatalf("error %q does not name user config %q", err, userPath)
	}
	if strings.Contains(err.Error(), projectPath) {
		t.Fatalf("error %q incorrectly names project config %q", err, projectPath)
	}
}

func TestResolve_KeySourcesReportsOriginTier(t *testing.T) {
	home := setTestHome(t)
	project := t.TempDir()
	writeRawConfigFixture(t, home, map[string]any{
		"export.enabled": true,
		"plugins": map[string]any{
			"user-plugin": map[string]any{"gates": true},
		},
		"process": "software-engineering",
	})
	writeRawConfigFixture(t, project, map[string]any{
		"process":      "design-lifecycle",
		"review_roots": []string{},
	})

	resolved, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := map[string]Scope{
		"export.enabled": ScopeUser,
		"plugins":        ScopeUser,
		"process":        ScopeProject,
		"review_roots":   ScopeProject,
	}
	if !reflect.DeepEqual(resolved.KeySources, want) {
		t.Fatalf("KeySources = %#v, want %#v", resolved.KeySources, want)
	}
	if _, ok := resolved.KeySources["install.auto_sync_disabled"]; ok {
		t.Fatal("KeySources contains a key absent from both tiers")
	}
}

func TestWriteKey_PreservesOtherKeysPresence(t *testing.T) {
	root := t.TempDir()
	writeRawConfigFixture(t, root, map[string]any{
		"auth.api_url":     "https://example.test",
		"export.enabled":   false,
		"plugins_disabled": []string{},
		"process":          "software-engineering",
		"review_roots":     []string{},
	})
	path := filepath.Join(root, ".weft", configFileName)
	before, err := loadRaw(path)
	if err != nil {
		t.Fatalf("loadRaw(before): %v", err)
	}

	if err := WriteKey(root, "install.auto_sync_disabled", true); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}
	after, err := loadRaw(path)
	if err != nil {
		t.Fatalf("loadRaw(after): %v", err)
	}

	for key, want := range before {
		got, ok := after[key]
		if !ok {
			t.Errorf("WriteKey removed untouched key %q", key)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("WriteKey changed untouched key %q from %#v to %#v", key, want, got)
		}
	}
	if got, ok := after["install.auto_sync_disabled"]; !ok || got != true {
		t.Fatalf("install.auto_sync_disabled = %#v (present=%v), want true", got, ok)
	}
}

func TestWriteKey_InvalidValueLeavesFileUnchanged(t *testing.T) {
	root := t.TempDir()
	writeRawConfigFixture(t, root, map[string]any{
		"auth.api_url": "https://example.test",
		"process":      "software-engineering",
	})
	path := filepath.Join(root, ".weft", configFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(before): %v", err)
	}

	err = WriteKey(root, "process", "true")
	if err == nil {
		t.Fatal("WriteKey accepted an invalid process value")
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("ReadFile(after): %v", readErr)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("invalid WriteKey changed file bytes:\nbefore=%q\nafter=%q", before, after)
	}
}

func TestWriteKey_RejectsUnknownKey(t *testing.T) {
	err := WriteKey(t.TempDir(), "unknown.key", true)
	if err == nil {
		t.Fatal("WriteKey accepted an unknown key")
	}
	if !strings.Contains(err.Error(), "unknown config key") {
		t.Fatalf("error = %q, want unknown-key guidance", err)
	}
	for _, key := range Keys() {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error = %q, missing valid key %q", err, key)
		}
	}
}

func TestDeleteKeyRemovesOnlyTheNamedKey(t *testing.T) {
	root := t.TempDir()
	original := map[string]any{
		"auth.api_url":               "https://example.test",
		"export.enabled":             true,
		"install.auto_sync_disabled": false,
		"plugins_disabled":           []any{"legacy"},
		"process":                    "software-engineering",
		"review_roots":               []any{"/review"},
	}
	writeRawConfigFixture(t, root, original)

	removed, err := DeleteKey(root, "process")
	if err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if !removed {
		t.Fatal("DeleteKey reported removed=false for a present key")
	}

	path := filepath.Join(root, ".weft", configFileName)
	after, err := loadRaw(path)
	if err != nil {
		t.Fatalf("loadRaw(after): %v", err)
	}
	if _, present := after["process"]; present {
		t.Fatal("process remains present after DeleteKey")
	}
	for key, want := range original {
		if key == "process" {
			continue
		}
		got, present := after[key]
		if !present {
			t.Errorf("DeleteKey removed untouched key %q", key)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("DeleteKey changed untouched key %q from %#v to %#v", key, want, got)
		}
	}
	if got := after["auth.api_url"]; got != original["auth.api_url"] {
		t.Fatalf("auth.api_url = %#v, want %#v", got, original["auth.api_url"])
	}

	expectedRaw := make(map[string]any, len(original)-1)
	for key, value := range original {
		if key != "process" {
			expectedRaw[key] = value
		}
	}
	expectedBytes, err := json.MarshalIndent(expectedRaw, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(expected): %v", err)
	}
	expectedBytes = append(expectedBytes, '\n')
	actualBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(after): %v", err)
	}
	if !reflect.DeepEqual(actualBytes, expectedBytes) {
		t.Fatalf("file bytes after DeleteKey:\n got=%q\nwant=%q", actualBytes, expectedBytes)
	}
}

func TestDeleteKeyAbsentKeyIsNoOp(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".weft", configFileName)
	writeRawConfigFixture(t, root, map[string]any{
		"auth.api_url": "https://example.test",
		"process":      "software-engineering",
	})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(before): %v", err)
	}

	removed, err := DeleteKey(root, "export.enabled")
	if err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if removed {
		t.Fatal("DeleteKey reported removed=true for an absent key")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(after): %v", err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("absent DeleteKey rewrote file:\nbefore=%q\nafter=%q", before, after)
	}
}

func TestDeleteKeyMissingFileCreatesNothing(t *testing.T) {
	root := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	path := filepath.Join(weftDir, configFileName)

	removed, err := DeleteKey(root, "process")
	if err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if removed {
		t.Fatal("DeleteKey reported removed=true for a missing file")
	}
	for _, candidate := range []string{weftDir, path} {
		if _, statErr := os.Stat(candidate); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("%s exists after absent DeleteKey or returned unexpected stat error: %v", candidate, statErr)
		}
	}
}

func TestDeleteKeyUnknownKey(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".weft", configFileName)
	writeRawConfigFixture(t, root, map[string]any{"process": "software-engineering"})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(before): %v", err)
	}

	removed, err := DeleteKey(root, "unknown.key")
	if err == nil {
		t.Fatal("DeleteKey accepted an unknown key")
	}
	if removed {
		t.Fatal("DeleteKey reported removed=true for an unknown key")
	}
	if !strings.Contains(err.Error(), "unknown.key") {
		t.Fatalf("error = %q, want unknown key", err)
	}
	for _, key := range Keys() {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error = %q, missing valid key %q", err, key)
		}
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("ReadFile(after): %v", readErr)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("unknown DeleteKey changed file:\nbefore=%q\nafter=%q", before, after)
	}
}

func TestDeleteKeyRejectsWriteWhenSiblingKeyIsInvalid(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".weft", configFileName)
	writeRawConfigFixture(t, root, map[string]any{
		"export.enabled": true,
		"process":        "true",
	})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(before): %v", err)
	}

	removed, err := DeleteKey(root, "export.enabled")
	if err == nil {
		t.Fatal("DeleteKey accepted an invalid sibling key")
	}
	if removed {
		t.Fatal("DeleteKey reported removed=true when validation rejected the write")
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("ReadFile(after): %v", readErr)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("rejected DeleteKey changed file:\nbefore=%q\nafter=%q", before, after)
	}
}

func TestDeleteKeyRepairsFileByRemovingTheInvalidKey(t *testing.T) {
	root := t.TempDir()
	writeRawConfigFixture(t, root, map[string]any{
		"export.enabled": true,
		"process":        "true",
	})

	removed, err := DeleteKey(root, "process")
	if err != nil {
		t.Fatalf("DeleteKey(process): %v", err)
	}
	if !removed {
		t.Fatal("DeleteKey reported removed=false for invalid present process key")
	}
	if _, err := Load(root); err != nil {
		t.Fatalf("Load after removing invalid process key: %v", err)
	}
}

func TestTierDefinesKey(t *testing.T) {
	root := t.TempDir()
	if err := WriteKey(root, "export.enabled", false); err != nil {
		t.Fatalf("WriteKey zero value: %v", err)
	}

	present, err := TierDefinesKey(root, "export.enabled")
	if err != nil {
		t.Fatalf("TierDefinesKey(present zero): %v", err)
	}
	if !present {
		t.Fatal("explicit false must count as a present tier override")
	}

	present, err = TierDefinesKey(root, "process")
	if err != nil {
		t.Fatalf("TierDefinesKey(absent): %v", err)
	}
	if present {
		t.Fatal("absent key reported as present")
	}

	present, err = TierDefinesKey(t.TempDir(), "export.enabled")
	if err != nil {
		t.Fatalf("TierDefinesKey(missing file): %v", err)
	}
	if present {
		t.Fatal("key in missing config file reported as present")
	}
}

// TestKeys_MatchesStructTags verifies that Keys() returns exactly the set of
// json tags on the Config struct. This catches drift when new config fields are
// added to the struct but not to Keys() (or vice versa).
func TestKeys_MatchesStructTags(t *testing.T) {
	var structTags []string
	rt := reflect.TypeOf(Config{})
	for i := 0; i < rt.NumField(); i++ {
		tag := rt.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		// Strip options like ",omitempty" to get the key name.
		if comma := strings.Index(tag, ","); comma != -1 {
			tag = tag[:comma]
		}
		structTags = append(structTags, tag)
	}
	sort.Strings(structTags)

	keys := Keys()
	sortedKeys := make([]string, len(keys))
	copy(sortedKeys, keys)
	sort.Strings(sortedKeys)

	if !reflect.DeepEqual(sortedKeys, structTags) {
		t.Errorf("Keys() = %v, but Config struct json tags = %v — these must stay in sync", sortedKeys, structTags)
	}
}

func TestPluginConfig_LoadFromFile(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join("testdata", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Plugins == nil {
		t.Fatal("Plugins map should not be nil")
	}
	pc, ok := cfg.Plugins["example-cloud"]
	if !ok {
		t.Fatal("expected example-cloud plugin entry")
	}
	want := PluginConfig{
		"gates":     true,
		"review":    false,
		"resources": false,
		"storage":   true,
		"patterns":  false,
		"quest":     false,
		"auth":      true,
		"meta":      false,
		"daemon":    false,
		"workspace": false,
	}
	if !reflect.DeepEqual(pc, want) {
		t.Fatalf("example-cloud plugin config = %+v, want %+v", pc, want)
	}

	if err := WriteKey(tmpDir, "plugins", cfg.Plugins); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}
	roundTrip, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load after WriteKey: %v", err)
	}
	if !reflect.DeepEqual(roundTrip.Plugins["example-cloud"], want) {
		t.Fatalf("round-trip plugin config = %+v, want %+v", roundTrip.Plugins["example-cloud"], want)
	}
}

func TestPluginConfig_WriteKeyAndLoad_Roundtrip(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := Default()
	cfg.Plugins = map[string]PluginConfig{
		"my-plugin": {
			"gates":     true,
			"resources": true,
			"storage":   false,
			"patterns":  true,
		},
		"other-plugin": {
			"gates":     false,
			"resources": false,
			"storage":   true,
			"patterns":  false,
		},
	}
	if err := WriteKey(tmpDir, "plugins", cfg.Plugins); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	loaded, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load after WriteKey: %v", err)
	}
	if loaded.Plugins == nil {
		t.Fatal("Plugins should not be nil after roundtrip")
	}
	if len(loaded.Plugins) != 2 {
		t.Fatalf("expected 2 plugins, got %d", len(loaded.Plugins))
	}

	mp := loaded.Plugins["my-plugin"]
	if !mp["gates"] || !mp["resources"] || mp["storage"] || !mp["patterns"] {
		t.Errorf("my-plugin mismatch: %+v", mp)
	}

	op := loaded.Plugins["other-plugin"]
	if op["gates"] || op["resources"] || !op["storage"] || op["patterns"] {
		t.Errorf("other-plugin mismatch: %+v", op)
	}
}

func TestPluginConfig_MissingPluginsKey_DefaultsToNil(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Config file with no "plugins" key at all.
	data := []byte(`{"export.enabled": true}`)
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Plugins should be nil (omitted), not an error.
	if cfg.Plugins != nil {
		t.Errorf("expected nil Plugins when key is missing, got %v", cfg.Plugins)
	}
}

func TestPluginConfig_EmptyPluginsMap(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	data := []byte(`{"plugins":{}}`)
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Plugins == nil {
		t.Error("Plugins should be empty map, not nil")
	}
	if len(cfg.Plugins) != 0 {
		t.Errorf("expected 0 plugins, got %d", len(cfg.Plugins))
	}
}

// TestPluginComponentConfig verifies that plugin component settings round-trip
// through WriteKey and Load correctly, covering all component types.
func TestPluginComponentConfig(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := Default()
	cfg.Plugins = map[string]PluginConfig{
		"example-cloud": {
			"gates":     true,
			"storage":   false,
			"resources": true,
			"patterns":  false,
		},
		"custom-plugin": {
			"gates":     false,
			"storage":   true,
			"resources": false,
			"patterns":  true,
		},
	}
	if err := WriteKey(tmpDir, "plugins", cfg.Plugins); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	loaded, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Plugins == nil {
		t.Fatal("Plugins should not be nil after roundtrip")
	}
	if len(loaded.Plugins) != 2 {
		t.Fatalf("expected 2 plugins, got %d", len(loaded.Plugins))
	}

	wc := loaded.Plugins["example-cloud"]
	if !wc["gates"] {
		t.Error("example-cloud: expected Gates=true")
	}
	if wc["storage"] {
		t.Error("example-cloud: expected Storage=false")
	}
	if !wc["resources"] {
		t.Error("example-cloud: expected Resources=true")
	}
	if wc["patterns"] {
		t.Error("example-cloud: expected Patterns=false")
	}

	cp := loaded.Plugins["custom-plugin"]
	if cp["gates"] {
		t.Error("custom-plugin: expected Gates=false")
	}
	if !cp["storage"] {
		t.Error("custom-plugin: expected Storage=true")
	}
	if cp["resources"] {
		t.Error("custom-plugin: expected Resources=false")
	}
	if !cp["patterns"] {
		t.Error("custom-plugin: expected Patterns=true")
	}
}

func TestWriteKey_EmptyPluginsStaysPresent(t *testing.T) {
	tmpDir := t.TempDir()

	// Presence matters even after pruning the last disabled-only entry: an
	// explicit project "plugins": {} must override user-enabled plugins.
	if err := WriteKey(tmpDir, "plugins", map[string]PluginConfig{
		"disabled-plugin": {"gates": false},
	}); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(tmpDir, ".weft", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	plugins, ok := raw["plugins"].(map[string]any)
	if !ok || len(plugins) != 0 {
		t.Fatalf("plugins = %#v (present=%v), want explicitly present empty object", raw["plugins"], ok)
	}

	loaded, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load after WriteKey: %v", err)
	}
	if loaded.Plugins == nil || len(loaded.Plugins) != 0 {
		t.Fatalf("loaded Plugins = %#v, want non-nil empty map", loaded.Plugins)
	}
}

func TestPluginConfig_Methods(t *testing.T) {
	pc := PluginConfig{
		"storage":   true,
		"gates":     true,
		"patterns":  false,
		"telemetry": true,
	}
	if !pc.AnyEnabled() {
		t.Fatal("AnyEnabled() = false, want true")
	}
	if got, want := pc.EnabledComponents(), []string{"gates", "storage", "telemetry"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("EnabledComponents() = %v, want %v", got, want)
	}
	if (PluginConfig{"gates": false}).AnyEnabled() {
		t.Fatal("AnyEnabled() = true for all-false map")
	}
}

func TestValidateReviewRoots(t *testing.T) {
	t.Run("valid absolute paths", func(t *testing.T) {
		if err := ValidateReviewRoots([]string{"/Users/dev/repo-a", "/Users/dev/repo-b"}); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("empty list is valid", func(t *testing.T) {
		if err := ValidateReviewRoots(nil); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("relative path rejected", func(t *testing.T) {
		err := ValidateReviewRoots([]string{"/valid/path", "relative/path"})
		if err == nil {
			t.Fatal("expected error for relative path")
		}
		if !strings.Contains(err.Error(), "relative/path") {
			t.Errorf("error should mention the bad path, got: %v", err)
		}
	})
}

func TestReviewRoots_RoundTrip(t *testing.T) {
	tmpDir := t.TempDir()

	reviewRoots := []string{"/Users/dev/repo-a", "/Users/dev/repo-b"}
	if err := WriteKey(tmpDir, "review_roots", reviewRoots); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	loaded, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if !reflect.DeepEqual(loaded.ReviewRoots, reviewRoots) {
		t.Errorf("ReviewRoots = %v, want %v", loaded.ReviewRoots, reviewRoots)
	}
}

func TestLoad_RejectsRelativeReviewRoots(t *testing.T) {
	tmpDir := t.TempDir()

	// Write a config file with a relative review root directly to bypass WriteKey.
	dir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"review_roots": ["relative/path"]}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(tmpDir)
	if err == nil {
		t.Fatal("expected error loading config with relative review root")
	}
	if !strings.Contains(err.Error(), "relative/path") {
		t.Errorf("error should mention the bad path, got: %v", err)
	}
}

func TestLoad_AcceptsAbsoluteReviewRoots(t *testing.T) {
	tmpDir := t.TempDir()

	reviewRoots := []string{"/abs/path/one", "/abs/path/two"}
	if err := WriteKey(tmpDir, "review_roots", reviewRoots); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	loaded, err := Load(tmpDir)
	if err != nil {
		t.Fatalf("Load should succeed with absolute paths: %v", err)
	}
	if len(loaded.ReviewRoots) != 2 {
		t.Errorf("expected 2 review roots, got %d", len(loaded.ReviewRoots))
	}
}

func TestWriteKey_EmptyReviewRootsStaysPresent(t *testing.T) {
	tmpDir := t.TempDir()

	// An explicit empty list is a tier override, not an omitted value: a project
	// must be able to suppress review roots inherited from the user tier.
	if err := WriteKey(tmpDir, "review_roots", []string{}); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(tmpDir, ".weft", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	reviewRoots, ok := raw["review_roots"].([]any)
	if !ok || len(reviewRoots) != 0 {
		t.Fatalf("review_roots = %#v (present=%v), want explicitly present empty array", raw["review_roots"], ok)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{name: "default config is valid", cfg: *Default()},
		{name: "empty config is valid", cfg: Config{}},
		{name: "valid process name", cfg: Config{Process: "software-engineering"}},
		{
			name:    "process true rejected",
			cfg:     Config{Process: "true"},
			wantErr: "looks like a boolean",
		},
		{
			name:    "process false rejected",
			cfg:     Config{Process: "false"},
			wantErr: "looks like a boolean",
		},
		{
			name:    "relative review root rejected",
			cfg:     Config{ReviewRoots: []string{"relative/path"}},
			wantErr: "must be an absolute path",
		},
		{
			name:    "empty plugin name in disabled list",
			cfg:     Config{PluginsDisabled: []string{"valid", ""}},
			wantErr: "empty plugin name",
		},
		{
			name: "plugin with no components enabled",
			cfg: Config{Plugins: map[string]PluginConfig{
				"my-plugin": {},
			}},
			wantErr: "no components enabled",
		},
		{
			name: "plugin with invalid uppercase component key",
			cfg: Config{Plugins: map[string]PluginConfig{
				"my-plugin": {"Gates": true},
			}},
			wantErr: "component key must match",
		},
		{
			name: "plugin with invalid spaced component key",
			cfg: Config{Plugins: map[string]PluginConfig{
				"my-plugin": {"x y": true},
			}},
			wantErr: "component key must match",
		},
		{
			name: "plugin with empty component key",
			cfg: Config{Plugins: map[string]PluginConfig{
				"my-plugin": {"": true},
			}},
			wantErr: "component key must match",
		},
		{
			name: "plugin with review component is valid",
			cfg: Config{Plugins: map[string]PluginConfig{
				"example-cloud": {"review": true},
			}},
		},
		{name: "multiple errors reported", cfg: Config{Process: "true", ReviewRoots: []string{"relative/path"}}, wantErr: "looks like a boolean"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestLoad_RejectsBooleanProcess(t *testing.T) {
	dir := t.TempDir()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"process":"true"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(dir)
	if err == nil {
		t.Fatal("expected error for process=true, got nil")
	}
	if !strings.Contains(err.Error(), "looks like a boolean") {
		t.Fatalf("error %q does not mention boolean", err.Error())
	}
}

func TestWriteKey_PreservesNonGenericKeys(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := []byte("{\n  \"mode\": \"cloud\",\n  \"auth.api_url\": \"https://bff.example.com\"\n}\n")
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := WriteKey(tmpDir, "process", "default"); err != nil {
		t.Fatalf("WriteKey: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(weftDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, `"mode": "cloud"`) {
		t.Fatalf("saved config lost mode: %s", text)
	}
	if !strings.Contains(text, `"auth.api_url": "https://bff.example.com"`) {
		t.Fatalf("saved config lost auth.api_url: %s", text)
	}
}

// TestConfigClone_DeepIndependence verifies Clone returns a fully independent
// copy: mutating the original's slices or nested maps must not affect the clone
// (CL5 R4 item 5 — the shallow `clone := *cfg` in mcp.ConfigTool.updateResolved
// aliased these reference-typed fields).
func TestConfigClone_DeepIndependence(t *testing.T) {
	orig := &Config{
		ExportEnabled:   true,
		Process:         "software-engineering",
		ReviewRoots:     []string{"/a", "/b"},
		PluginsDisabled: []string{"legacy"},
		Plugins: map[string]PluginConfig{
			"weft-local": {"storage": true, "gates": true},
		},
	}

	clone := orig.Clone()
	if !reflect.DeepEqual(orig, clone) {
		t.Fatalf("clone not equal to original:\n orig=%+v\nclone=%+v", orig, clone)
	}

	// Mutate every reference-typed field on the original.
	orig.ReviewRoots[0] = "/MUTATED"
	orig.ReviewRoots = append(orig.ReviewRoots, "/c")
	orig.PluginsDisabled[0] = "MUTATED"
	orig.Plugins["weft-local"]["storage"] = false
	orig.Plugins["new-plugin"] = PluginConfig{"x": true}

	if clone.ReviewRoots[0] != "/a" {
		t.Errorf("clone ReviewRoots[0] aliased: got %q, want /a", clone.ReviewRoots[0])
	}
	if len(clone.ReviewRoots) != 2 {
		t.Errorf("clone ReviewRoots length changed: got %d, want 2", len(clone.ReviewRoots))
	}
	if clone.PluginsDisabled[0] != "legacy" {
		t.Errorf("clone PluginsDisabled[0] aliased: got %q, want legacy", clone.PluginsDisabled[0])
	}
	if !clone.Plugins["weft-local"]["storage"] {
		t.Error("clone Plugins nested map aliased: storage flipped to false")
	}
	if _, exists := clone.Plugins["new-plugin"]; exists {
		t.Error("clone Plugins map aliased: new-plugin leaked into clone")
	}
}

// TestConfigClone_NilReceiver and nil reference fields.
func TestConfigClone_NilSafety(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.Clone(); got != nil {
		t.Errorf("nil receiver Clone = %+v, want nil", got)
	}

	empty := &Config{}
	clone := empty.Clone()
	if clone == nil {
		t.Fatal("Clone of empty config returned nil")
	}
	if clone.ReviewRoots != nil || clone.PluginsDisabled != nil || clone.Plugins != nil {
		t.Errorf("Clone of empty config allocated non-nil reference fields: %+v", clone)
	}
}
