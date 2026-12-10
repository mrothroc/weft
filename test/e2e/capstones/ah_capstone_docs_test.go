package capstones

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func ahDocManifest(t *testing.T, dir, name, declarations string) string {
	t.Helper()
	path := filepath.Join(dir, "plugin.yaml")
	body := "name: " + name + "\nversion: 1.0.0\ntransport: stdio\nbinary: unused\nbundle:\n  docs:\n" + declarations
	ahWrite(t, path, body)
	return path
}

func ahDocRank(t *testing.T, h ahHost) {
	f := e2eutil.NewIsolatedEnv(t)
	project := filepath.Join(f.Root, ".weft/plugins/aaa-project")
	user := filepath.Join(f.Home, ".weft/plugins/zzz-user")
	source := "{{invoke \"tasks\" \"list\"}}\n"
	for _, p := range []struct{ dir, name string }{{project, "aaa-project"}, {user, "zzz-user"}} {
		ahDocManifest(t, p.dir, p.name, "    - {topic: design-documents, description: AH rank, path: doc.md}\n")
		ahWrite(t, filepath.Join(p.dir, "doc.md"), source)
	}
	t.Run("project_over_user_over_bundled", func(t *testing.T) {
		for _, want := range []struct {
			owner, source, dir string
			rank               int
		}{{"aaa-project", "project", project, 4}, {"zzz-user", "user", user, 3}, {"weft-local", "bundled", "", 1}} {
			r := f.CLI(t, h.binary, 0, "docs", "get", "design-documents", "--provenance", "--output", "json")
			object := e2eutil.DecodeObject(t, r.Out)
			p, ok := object["provenance"].(map[string]any)
			if !ok {
				t.Fatal("missing provenance")
			}
			ahFields(t, p, map[string]any{"owner": want.owner, "source": want.source, "source_rank": want.rank, "revision_status": "unknown"})
			content, ok := object["content"].(string)
			if !ok {
				t.Fatal("missing rendered body")
			}
			ahFields(t, p, map[string]any{"rendered_sha256": e2eutil.HashString(content)})
			if want.dir != "" {
				ahFields(t, p, map[string]any{"resolved_path": filepath.Join(want.dir, "doc.md"), "read_mode": "live", "source_sha256": e2eutil.HashString(source)})
				if content != "weft tasks list\n" {
					t.Fatalf("CLI rendered body=%q", content)
				}
			} else {
				ahFields(t, p, map[string]any{"bundled_comparison": "same"})
				reference, ok := p["bundled_reference"].(map[string]any)
				if !ok {
					t.Fatal("missing immutable bundled reference")
				}
				ahFields(t, reference, map[string]any{"owner": want.owner, "source_sha256": p["source_sha256"]})
			}
			listing := f.CLI(t, h.binary, 0, "docs", "list", "--output", "json")
			var topics []map[string]any
			if err := json.Unmarshal([]byte(listing.Out), &topics); err != nil {
				t.Fatalf("list JSON: %v: %s", err, listing.Out)
			}
			found := false
			for _, topic := range topics {
				if topic["name"] == "design-documents" {
					found = true
					ahFields(t, topic, map[string]any{"owner": want.owner, "source": want.source})
				}
			}
			if !found {
				t.Fatal("topic absent from CLI catalog")
			}
			if want.dir != "" {
				if err := os.RemoveAll(want.dir); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	t.Run("source_and_rendered_hashes", func(t *testing.T) {
		ahDocManifest(t, project, "aaa-project", "    - {topic: design-documents, description: AH rank, path: doc.md}\n")
		ahWrite(t, filepath.Join(project, "doc.md"), source)
		m := e2eutil.DecodeObject(t, f.CLI(t, h.binary, 0, "docs", "get", "design-documents", "--provenance", "--output", "json").Out)
		p := m["provenance"].(map[string]any)
		ahFields(t, p, map[string]any{"source_sha256": e2eutil.HashString(source), "rendered_sha256": e2eutil.HashString("weft tasks list\n")})
		if p["source_sha256"] == p["rendered_sha256"] {
			t.Fatal("fixture failed to distinguish source/rendered hashes")
		}
	})
}

func ahCatalog(body string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(body, "\n") {
		if rest, ok := strings.CutPrefix(line, "- **"); ok {
			name, description, ok := strings.Cut(rest, "**: ")
			if ok && (strings.HasPrefix(name, "refresh-") || strings.HasPrefix(name, "refreshprobe:refresh-")) {
				out[name] = description
			}
		}
	}
	return out
}

func ahLiveTopics(t *testing.T, h ahHost) {
	f := e2eutil.NewIsolatedEnv(t)
	dir := filepath.Join(f.Root, ".weft/plugins/refreshprobe")
	initial := "    - {topic: refresh-stable, description: ORIGINAL, path: stable.md}\n    - {topic: refresh-doomed, description: DOOMED, path: doomed.md}\n"
	path := ahDocManifest(t, dir, "refreshprobe", initial)
	for _, name := range []string{"stable", "doomed", "new"} {
		ahWrite(t, filepath.Join(dir, name+".md"), name+" body")
	}
	m := ahStartMCP(t, h.binary, f, true)
	t.Run("changed_added_removed_bare_and_qualified", func(t *testing.T) {
		old := m.docs(t, "get", "refresh-stable")
		if old.bad || old.body != "stable body" {
			t.Fatalf("initial docs: %+v", old)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		before := e2eutil.ReadTestFile(t, path)
		changed := "    - {topic: refresh-stable, description: MUTATED!, path: new.md}\n    - {topic: refresh-new, description: NEW, path: new.md}\n"
		ahDocManifest(t, dir, "refreshprobe", changed)
		after := e2eutil.ReadTestFile(t, path)
		if len(after) > len(before) {
			t.Fatal("instrument: same-size manifest fixture grew")
		}
		ahWrite(t, path, after+strings.Repeat(" ", len(before)-len(after)))
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if e2eutil.HashString(e2eutil.ReadTestFile(t, path)) == e2eutil.HashString(before) {
			t.Fatal("manifest mutation did not land")
		}
		for _, prefix := range []string{"", "refreshprobe:"} {
			for _, topic := range []string{"refresh-stable", "refresh-new"} {
				r := m.docs(t, "get", prefix+topic)
				if r.bad || r.body != "new body" {
					t.Errorf("live topic %s: body=%q error=%t", prefix+topic, r.body, r.bad)
				}
			}
			if r := m.docs(t, "get", prefix+"refresh-doomed"); !r.bad {
				t.Error("removed topic still admitted")
			}
		}
		r := m.docs(t, "list", "")
		want := map[string]string{"refresh-stable": "MUTATED!", "refresh-new": "NEW", "refreshprobe:refresh-stable": "MUTATED!", "refreshprobe:refresh-new": "NEW"}
		if got := ahCatalog(r.body); !reflect.DeepEqual(got, want) {
			t.Fatalf("live catalog=%v want=%v", got, want)
		}
		r.evidence(t, m, "disabled")
	})
	t.Run("manifest_failure_preserves_snapshot", func(t *testing.T) {
		before := m.docs(t, "list", "")
		ahWrite(t, path, "invalid: [")
		after := m.docs(t, "list", "")
		if after.bad || !reflect.DeepEqual(ahCatalog(before.body), ahCatalog(after.body)) {
			t.Fatalf("manifest fallback catalog changed: %s", after.body)
		}
		status := regexp.MustCompile(`(?m)^SNAPSHOT refreshprobe \[project\] read_mode=snapshot snapshot_at=\S+ source_sha256=\S+ fallback_reason=".*" revision_status=unknown revision_reason=".*"$`)
		if !status.MatchString(after.body) {
			t.Fatalf("snapshot owner record absent: %s", after.body)
		}
		r := m.docs(t, "get", "refresh-new")
		if r.bad || r.body != "new body" {
			t.Fatalf("fallback body: %+v", r)
		}
	})
}

var ahScope = regexp.MustCompile(`(?m)^Scope: (SNAPSHOT|INDETERMINATE) plugin inventory snapshot_at=([^;]+); registered manifests only; plugin discovery is a boot snapshot; checks detect directory-entry changes only; restart to rediscover plugins\.$`)

func ahInventory(t *testing.T, h ahHost) {
	f := e2eutil.NewIsolatedEnv(t)
	start := time.Now()
	m := ahStartMCP(t, h.binary, f, true)
	first := m.docs(t, "list", "")
	matches := ahScope.FindAllStringSubmatch(first.body, -1)
	if len(matches) != 1 || matches[0][1] != "SNAPSHOT" {
		t.Fatalf("inventory snapshot age missing: %s", first.body)
	}
	h.observe("docs_inventory", -1, matches[0][1])
	stamp := matches[0][2]
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || timefmt.Format(at) != stamp || at.Before(start) || at.After(time.Now()) {
		t.Fatalf("inventory snapshot age invalid %q: %v", stamp, err)
	}
	t.Run("known_baseline_age_stays_fixed", func(t *testing.T) {
		r := m.docs(t, "list", "")
		next := ahScope.FindAllStringSubmatch(r.body, -1)
		if len(next) != 1 || next[0][2] != stamp {
			t.Fatalf("inventory age changed: %s", r.body)
		}
		r.evidence(t, m, "disabled")
	})
	t.Run("directory_change_does_not_rediscover", func(t *testing.T) {
		dir := filepath.Join(f.Root, ".weft/plugins/lateprobe")
		ahDocManifest(t, dir, "lateprobe", "    - {topic: ah-late, description: Late, path: late.md}\n")
		ahWrite(t, filepath.Join(dir, "late.md"), "late body")
		r := m.docs(t, "list", "")
		next := ahScope.FindAllStringSubmatch(r.body, -1)
		if len(next) != 1 || next[0][2] != stamp {
			t.Fatalf("inventory baseline age lost: %s", r.body)
		}
		if !m.docs(t, "get", "ah-late").bad {
			t.Fatal("unexpected live plugin discovery")
		}
		wantLine := "SNAPSHOT inventory: added project/lateprobe; restart required to rediscover plugins"
		found := false
		for _, line := range strings.Split(r.body, "\n") {
			found = found || line == wantLine
		}
		if !found {
			t.Fatalf("inventory change record absent: %s", r.body)
		}
		t.Logf("inventory evidence: %s", r.body)
	})
}
