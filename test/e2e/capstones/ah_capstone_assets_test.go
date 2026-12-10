package capstones

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

var ahAssetResult = regexp.MustCompile(`^result=([A-Z_]+) stale=([0-9]+) missing=([0-9]+) new=([0-9]+) obsolete=([0-9]+) drift=([0-9]+) conflict=([0-9]+) unmanaged=([0-9]+) skipped=([0-9]+)$`)

var ahAssetFinding = regexp.MustCompile(`^([A-Z_]+) path=("(?:[^"\\]|\\.)*") source=("(?:[^"\\]|\\.)*") reason=("(?:[^"\\]|\\.)*")$`)

func ahSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		value := fmt.Sprintf("%s %s", info.Mode(), info.ModTime())
		if !info.IsDir() {
			value += e2eutil.HashString(e2eutil.ReadTestFile(t, path))
		}
		out[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func ahAssetCheck(t *testing.T, h ahHost, f e2eutil.IsolatedEnv, code int, state, kind, path string) {
	t.Helper()
	before := ahSnapshot(t, filepath.Join(f.Home, ".claude"))
	r := f.CLI(t, h.binary, code, "install", "--check-assets", "--client", "claude-code", "--scope", "user")
	results, found, managed := 0, false, -1
	var emitted string
	for _, line := range strings.Split(r.Out, "\n") {
		if match := ahAssetResult.FindStringSubmatch(line); match != nil {
			results++
			emitted = match[1]
			if match[1] != state {
				t.Errorf("asset result=%s want=%s", match[1], state)
			}
		}
		if match := ahAssetFinding.FindStringSubmatch(line); match != nil {
			p, e := strconv.Unquote(match[2])
			if e != nil {
				t.Fatal(e)
			}
			found = found || (match[1] == kind && p == path)
		}
		if strings.HasPrefix(line, "index_version=") {
			_, value, ok := strings.Cut(line, " managed=")
			if !ok {
				t.Fatal("malformed managed count")
			}
			var err error
			managed, err = strconv.Atoi(value)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if results != 1 || emitted == "" || managed < 0 || (state == "IN_SYNC" && managed == 0) || (kind != "" && !found) {
		t.Fatalf("asset envelope absent/incomplete: result records=%d emitted=%q managed=%d finding=%t\n%s", results, emitted, managed, found, r.Out)
	}
	if !reflect.DeepEqual(before, ahSnapshot(t, filepath.Join(f.Home, ".claude"))) {
		t.Fatal("read-only asset check changed managed filesystem")
	}
	h.observe("assets", code, emitted)
	t.Logf("AC8 assets exit=%d result=%s finding=%s", code, state, kind)
}

func ahAssets(t *testing.T, h ahHost) {
	t.Run("absent_index", func(t *testing.T) {
		f := e2eutil.NewIsolatedEnv(t)
		sentinel := filepath.Join(f.Home, ".claude.json")
		ahWrite(t, sentinel, "{PRIVATE_AH_CONFIG invalid json")
		before := ahSnapshot(t, sentinel)
		ahAssetCheck(t, h, f, 3, "INDEX_ABSENT", "", "")
		if !reflect.DeepEqual(before, ahSnapshot(t, sentinel)) {
			t.Fatal("private config changed")
		}
		if _, err := os.Stat(filepath.Join(f.Home, ".claude")); !os.IsNotExist(err) {
			t.Fatal("absent managed directory created")
		}
	})
	t.Run("empty_index", func(t *testing.T) {
		f := e2eutil.NewIsolatedEnv(t)
		ahWrite(t, filepath.Join(f.Home, ".claude/.weft-managed-index.json"), `{"schema_version":1,"weft_version":"fixture","client":"claude-code","scope":"user","entries":[]}`)
		ahAssetCheck(t, h, f, 3, "EMPTY_INDEX", "", "")
	})
	// These arms share one installation; checks themselves must never modify it.
	f := e2eutil.NewIsolatedEnv(t)
	dir := filepath.Join(f.Root, ".weft/plugins/assetprobe")
	source := filepath.Join(dir, "skill.md")
	ahWrite(t, filepath.Join(dir, "plugin.yaml"), "name: assetprobe\nversion: 1.0.0\ntransport: stdio\nbinary: unused\nbundle:\n  skills:\n    - {id: ah-probe, path: skill.md, title: AH probe, description: Test asset freshness}\n")
	original := "# AH probe\n\nFIRST fixture body.\n"
	ahWrite(t, source, original)
	f.CLI(t, h.binary, 0, "install", "--client", "claude-code", "--scope", "user")
	installed := filepath.Join(f.Home, ".claude/skills/ah-probe/SKILL.md")
	saved := e2eutil.ReadTestFile(t, installed)
	t.Run("installed_in_sync", func(t *testing.T) { ahAssetCheck(t, h, f, 0, "IN_SYNC", "", "") })
	t.Run("stale_managed_source", func(t *testing.T) {
		changed := strings.Replace(original, "FIRST", "OTHER", 1)
		ahWrite(t, source, changed)
		t.Cleanup(func() { ahWrite(t, source, original) })
		if e2eutil.HashString(changed) == e2eutil.HashString(original) || strings.Count(changed, "OTHER") != 1 {
			t.Fatal("source mutation did not land")
		}
		ahAssetCheck(t, h, f, 1, "CHANGES_REQUIRED", "STALE", installed)
	})
	t.Run("user_drift", func(t *testing.T) {
		ahWrite(t, installed, saved+"\nUser change.\n")
		t.Cleanup(func() { ahWrite(t, installed, saved) })
		ahAssetCheck(t, h, f, 1, "CHANGES_REQUIRED", "DRIFT", installed)
	})
	t.Run("invalid_invocation", func(t *testing.T) {
		r := f.CLI(t, h.binary, 2, "install", "--check-assets", "--client", "claude-code", "--force")
		for _, line := range strings.Split(r.Out, "\n") {
			if ahAssetResult.MatchString(line) {
				t.Fatal("invalid invocation returned asset assessment")
			}
		}
	})
	ahAssetCheck(t, h, f, 0, "IN_SYNC", "", "")
}
