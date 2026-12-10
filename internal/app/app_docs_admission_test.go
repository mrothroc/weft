package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

func assertAdmissionBody(t *testing.T, owner, topic, want string, found bool, diagnostic string) {
	t.Helper()
	catalog := docs.SnapshotTopicCatalog(nil)
	for _, name := range []string{topic, owner + ":" + topic} {
		body, ok, err := catalog.GetForSurface(name, "", docs.MCP)
		if err != nil || ok != found || body != want {
			t.Fatalf("%s: %s body=%q found=%v err=%v", diagnostic, name, body, ok, err)
		}
	}
}

func TestReadDocDeclarations_AdmissionMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		reader, fail     bool
	}{
		{"pathless reader", "", "", true, false},
		{"pathless nil", "", "", false, false},
		{"nil reader", "body.md", "", false, false},
		{"failed read", "body.md", "", true, true},
		{"empty", "body.md", "", true, false},
		{"nonempty", "body.md", "real body", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, topic := "admission-probe", "admission-body"
			scope := docs.PluginDocScope{Owner: owner, Tier: plugin.SourceProject, Rank: 4}
			t.Cleanup(func() { docs.ReplacePluginTopicSet(scope, nil) })
			bundle := &plugin.Bundle{Docs: []plugin.BundleDoc{{Topic: topic, Path: tc.path}}}
			calls := 0
			failed := tc.fail
			var reader func(string) ([]byte, error)
			if tc.reader {
				reader = func(string) ([]byte, error) {
					calls++
					if failed {
						return nil, os.ErrNotExist
					}
					return []byte(tc.body), nil
				}
			}
			registrations, failures := readDocDeclarations(bundle, owner, docs.SourceInfo{Tier: scope.Tier, Rank: scope.Rank}, reader)
			valid := tc.path != "" && tc.reader && !tc.fail
			docs.ReplacePluginTopicSet(scope, registrations)
			if tc.path == "" {
				if failures != topic+": documentation path is required" || registrations[0].HasSnapshot || calls != 0 {
					t.Fatalf("pathless declaration must report named admission failure and have no snapshot: failures=%q snapshot=%v calls=%d", failures, registrations[0].HasSnapshot, calls)
				}
				assertAdmissionBody(t, owner, topic, "", false, "pathless new topic must not resolve successfully")
			} else if !valid && !strings.Contains(failures, topic+":") {
				t.Fatalf("failed admission must name topic: %q", failures)
			}
			if valid {
				if tc.body == "" {
					// Verify the fallback before ancillary snapshot assertions so this control
					// detects accidental rejection of a genuinely read zero-byte body.
					failed = true
					next, failure := readDocDeclarations(bundle, owner, docs.SourceInfo{Tier: scope.Tier, Rank: scope.Rank}, reader)
					docs.ReplacePluginTopicSet(scope, next)
					if failure == "" {
						t.Fatal("expected read failure")
					}
					assertAdmissionBody(t, owner, topic, "", true, "genuinely read empty snapshot must remain found after read failure")
				} else {
					assertAdmissionBody(t, owner, topic, tc.body, true, "successful body read")
					bundle.Docs[0].Path = ""
					next, failure := readDocDeclarations(bundle, owner, docs.SourceInfo{Tier: scope.Tier, Rank: scope.Rank}, reader)
					if failure == "" {
						t.Fatal("pathless declaration must report named admission failure and have no snapshot")
					}
					docs.ReplacePluginTopicSet(scope, next)
					assertAdmissionBody(t, owner, topic, tc.body, true, "pathless declaration must retain genuine prior snapshot")
				}
				if !registrations[0].HasSnapshot || failures != "" {
					t.Fatalf("successful read must admit snapshot: %q", failures)
				}
			} else {
				assertAdmissionBody(t, owner, topic, "", false, "failed new admission must not resolve")
			}
		})
	}
	t.Run("joined failures", func(t *testing.T) {
		bundle := &plugin.Bundle{Docs: []plugin.BundleDoc{{Topic: "first"}, {Topic: "second"}}}
		_, failure := readDocDeclarations(bundle, "joined", docs.SourceInfo{}, nil)
		if failure != "first: documentation path is required; second: documentation path is required" {
			t.Fatalf("pathless declaration must report named admission failure and have no snapshot: %q", failure)
		}
	})
}

func TestDocManifestSource_RefreshStateMode(t *testing.T) {
	_, dir, write := docRefreshFixture(t)
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	source := &docManifestSource{dp: plugin.DiscoveredPlugin{Manifest: manifest, Dir: dir, Source: plugin.SourceProject, ReadFile: func(path string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, path)) }}}
	check := func(state, mode, diagnostic string) {
		t.Helper()
		line, _ := source.refresh(nil)
		if !strings.HasPrefix(line, state+" refreshprobe [project] read_mode="+mode+" ") {
			t.Fatalf("%s: %s", diagnostic, line)
		}
	}
	check("CURRENT", "live", "readable bodies must report CURRENT read_mode=live")
	if source.observed.IsZero() || source.digest != docs.Digest(string(raw)) {
		t.Fatal("successful manifest observation must have timestamp and exact digest")
	}
	for _, body := range []string{"", "retained body"} {
		if err := os.WriteFile(filepath.Join(dir, "saved.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		write("    - {topic: refresh-saved, path: saved.md}\n")
		check("CURRENT", "live", "readable bodies must report CURRENT read_mode=live")
		assertAdmissionBody(t, "refreshprobe", "refresh-saved", body, true, "readable body")
		prior := source.observed
		if err := os.Remove(filepath.Join(dir, "saved.md")); err != nil {
			t.Fatal(err)
		}
		write("    - {topic: refresh-saved, path: saved.md}\n    - {topic: refresh-unreadable, path: missing.md}\n")
		check("SNAPSHOT", "snapshot", "partial admission must report SNAPSHOT read_mode=snapshot")
		raw, err = os.ReadFile(filepath.Join(dir, "plugin.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if source.observed.Before(prior) || source.digest != docs.Digest(string(raw)) {
			t.Fatal("body snapshot mode must preserve new manifest observation")
		}
		assertAdmissionBody(t, "refreshprobe", "refresh-saved", body, true, "genuinely read empty snapshot must remain found after read failure")
		assertAdmissionBody(t, "refreshprobe", "refresh-unreadable", "", false, "unreadable new topic must remain absent")
		if err := os.WriteFile(filepath.Join(dir, "saved.md"), []byte("restored"), 0600); err != nil {
			t.Fatal(err)
		}
		write("    - {topic: refresh-saved, path: saved.md}\n")
		check("CURRENT", "live", "readable bodies must report CURRENT read_mode=live")
		assertAdmissionBody(t, "refreshprobe", "refresh-saved", "restored", true, "restored body")
	}
	for _, failure := range []string{"missing", "malformed", "identity", "pathless"} {
		for _, observed := range []bool{false, true} {
			t.Run(failure+map[bool]string{false: "/initial", true: "/observed"}[observed], func(t *testing.T) {
				probe := *source
				if !observed {
					probe = docManifestSource{dp: source.dp}
				}
				oldTime, oldDigest := probe.observed, probe.digest
				switch failure {
				case "missing":
					if err := os.Remove(filepath.Join(dir, "plugin.yaml")); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
				case "malformed":
					if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("[broken"), 0600); err != nil {
						t.Fatal(err)
					}
				case "identity":
					if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("name: changed\nversion: 1.0.0\ntransport: stdio\nbinary: unused\n"), 0600); err != nil {
						t.Fatal(err)
					}
				case "pathless":
					write("    - {topic: refresh-pathless}\n")
				}
				state := "INDETERMINATE"
				if observed {
					state = "SNAPSHOT"
				}
				line, _ := probe.refresh(nil)
				if !strings.HasPrefix(line, state+" refreshprobe [project] read_mode=snapshot ") || probe.observed != oldTime || probe.digest != oldDigest {
					t.Fatalf("manifest failure must retain observation and never report CURRENT: %s", line)
				}
				if failure == "pathless" {
					assertAdmissionBody(t, "refreshprobe", "refresh-pathless", "", false, "pathless new topic must not resolve successfully")
				}
			})
		}
	}
	source.dp.Source = plugin.SourceEmbedded
	if line, _ := source.refresh(nil); !strings.HasPrefix(line, "BUILD-BOUND refreshprobe [embedded] read_mode=embedded ") {
		t.Fatal(line)
	}
}

func TestTopicSetRefresh_PathlessManifestRejected(t *testing.T) {
	for _, format := range []string{"yaml", "json"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			dp := plugin.DiscoveredPlugin{Dir: dir, Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "pathless-probe"}}
			name, body := "plugin.yaml", "name: pathless-probe\nversion: 1.0.0\ntransport: stdio\nbinary: unused\nbundle:\n  docs:\n    - {topic: absent}\n"
			if format == "json" {
				dp.PackageJSON = &plugin.PackageManifest{}
				name, body = "plugin.json", `{"name":"pathless-probe","version":"1.0.0","transport":"stdio","entry_point":"unused","bundle":{"docs":[{"topic":"absent"}]}}`
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			source := &docManifestSource{dp: dp}
			line, _ := source.refresh(nil)
			if !strings.HasPrefix(line, "INDETERMINATE ") || !strings.Contains(line, "bundle.docs[0].path is required") {
				t.Fatalf("pathless manifest must be rejected, never CURRENT: %s", line)
			}
		})
	}
}
