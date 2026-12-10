package docs

import (
	"bytes"
	"embed"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
)

func TestResolveMissingEmbeddedSourceFailsClosed(t *testing.T) {
	isolateRegistry(t)
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	RegisterPluginTopicWithSource("lower", "missing-proof", "", "valid", "", nil, SourceInfo{Tier: "bundled", Rank: 1})
	RegisterPluginTopicsFor("broken", []Topic{{Name: "missing-proof"}}, embed.FS{}, []string{"missing.md"})
	if body, ok := Get("missing-proof", ""); ok || body != "" {
		t.Fatalf("missing source returned (%q, %v)", body, ok)
	}
	for _, want := range []string{"ERROR", "missing-proof", "broken", "embedded", "missing.md", "file does not exist"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("diagnostic missing %q: %s", want, log.String())
		}
	}
}
func TestResolveSnapshotProvenance(t *testing.T) {
	isolateRegistry(t)
	for _, body := range []string{"snapshot", ""} {
		RegisterPluginTopicWithSource("owner", "snapshot-proof", "", body, "lost.md", func(string) ([]byte, error) { return nil, errors.New("removed") })
		r, ok := Resolve("snapshot-proof", "", nil)
		if !ok || r.Content != body || r.Provenance.ReadMode != "snapshot" || r.Provenance.FallbackReason != "removed" || r.Provenance.SourceSHA256 != Digest(body) {
			t.Fatalf("snapshot lost: %+v, %v", r, ok)
		}
	}
}
func TestOwnerlessTopicsIgnoreDisabledEmptyOwner(t *testing.T) {
	isolateRegistry(t)
	RegisterPluginTopics([]Topic{{Name: "unowned-embed"}}, content, []string{"platform-overview.md"})
	RegisterPluginTopicWithContent("", "unowned-content", "", "body")
	disabled := map[string]struct{}{"": {}}
	for _, name := range []string{"unowned-embed", "unowned-content"} {
		if _, ok := GetExcluding(name, "", disabled); !ok {
			t.Fatal(name)
		}
		found := false
		for _, row := range TopicsExcluding(disabled) {
			if row.Name == name {
				found = true
			}
		}
		if !found {
			t.Fatal("list missing", name)
		}
	}
}
func TestRegistrationReplacesChangedSourcePath(t *testing.T) {
	isolateRegistry(t)
	for _, path := range []string{"old", "new"} {
		RegisterPluginTopicWithSource("owner", "path-proof", "", path, path, func(p string) ([]byte, error) { return []byte(p), nil }, SourceInfo{Tier: "user", Rank: 3, ResolvedPath: path})
	}
	if len(contentTopics) != 1 {
		t.Fatalf("entries=%d, want 1", len(contentTopics))
	}
	r, ok := Resolve("path-proof", "", nil)
	if !ok || r.Content != "new" || r.Provenance.ResolvedPath != "new" {
		t.Fatalf("%+v", r)
	}
}
func TestResolveProvenanceSameRead(t *testing.T) {
	isolateRegistry(t)
	calls := 0
	source := "{{invoke \"docs\" \"list\"}}"
	RegisterPluginTopicWithSource("owner", "read-proof", "", "snapshot", "live", func(string) ([]byte, error) {
		calls++
		if calls > 1 {
			return []byte("wrong"), nil
		}
		return []byte(source), nil
	})
	r, ok, err := ResolveForSurface("read-proof", "", nil, CLI)
	if err != nil || !ok || calls != 1 || r.Content != "weft docs list" || r.Provenance.SourceSHA256 != Digest(source) || r.Provenance.RenderedSHA256 != Digest(r.Content) {
		t.Fatalf("calls=%d result=%+v err=%v", calls, r, err)
	}
}

func TestBundledReferenceOutcomes(t *testing.T) {
	parse := func([]byte) (string, map[string][]string, error) {
		return "provider", map[string][]string{"topic": {"body.md"}}, nil
	}
	for _, tc := range []struct {
		name, source, want string
		second             bool
	}{
		{"equal", "body", "same", false}, {"changed", "other", "different", false}, {"duplicate", "body", "ambiguous", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{"staged/a/plugin.yaml": {Data: []byte("manifest")}, "staged/a/body.md": {Data: []byte("body")}}
			if tc.second {
				files["staged/b/plugin.yaml"] = &fstest.MapFile{Data: []byte("manifest")}
				files["staged/b/body.md"] = &fstest.MapFile{Data: []byte("body")}
			}
			got, ref, reason := CompareBundledReference(files, "topic", tc.source, parse)
			if got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
			if got == "ambiguous" {
				if ref != nil || reason == "" {
					t.Fatal("ambiguous reference must be explained")
				}
			} else if ref == nil || ref.SourceSHA256 != Digest("body") {
				t.Fatalf("%+v", ref)
			}
			got, _, reason = CompareBundledReference(files, "absent", "", parse)
			if got != "unavailable" || reason == "" {
				t.Fatal(got, reason)
			}
		})
	}
}
func TestDocsProvenanceRevisionUnknown(t *testing.T) {
	isolateRegistry(t)
	RegisterPluginTopicWithContent("owner", "revision-proof", "", "body")
	r, _ := Resolve("revision-proof", "", nil)
	if r.Provenance.RevisionStatus != "unknown" || r.Provenance.RevisionReason == "" {
		t.Fatalf("%+v", r)
	}
}

func TestRankPrefersPresentSnapshot(t *testing.T) {
	isolateRegistry(t)
	source := SourceInfo{Tier: "embedded", Rank: 2, ResolvedPath: "embed://owner/body.md"}
	RegisterPluginTopicsFor("owner", []Topic{{Name: "snapshot-tie"}}, embed.FS{}, []string{"body.md"}, source)
	RegisterPluginTopicWithSource("owner", "snapshot-tie", "", "snapshot", "body.md", nil, source)
	r, ok := Resolve("snapshot-tie", "", nil)
	if !ok || r.Content != "snapshot" {
		t.Fatalf("snapshot tie: found=%v content=%q", ok, r.Content)
	}
}

func TestBundledReferenceSkipsNonPluginDirectory(t *testing.T) {
	files := fstest.MapFS{
		"staged/a-not-plugin/readme": {Data: []byte("notes")},
		"staged/b/plugin.yaml":       {Data: []byte("manifest")},
		"staged/b/body.md":           {Data: []byte("body")},
	}
	parse := func([]byte) (string, map[string][]string, error) {
		return "provider", map[string][]string{"topic": {"body.md"}}, nil
	}
	got, ref, reason := CompareBundledReference(files, "topic", "body", parse)
	if got != "same" || ref == nil || reason != "" {
		t.Fatalf("comparison=%s reference=%v reason=%s", got, ref, reason)
	}
}

func TestResolveColonTopicRankedAlongsideQualifiedName(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		literalRank, qualifiedRank int
		wantOwner, wantBody        string
	}{
		{"literal wins", 4, 3, "literal", "literal body"},
		{"qualified wins", 3, 4, "a", "qualified body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateRegistry(t)
			RegisterPluginTopicWithSource("literal", "a:b", "", "literal body", "", nil, SourceInfo{Tier: map[int]string{4: "project", 3: "user"}[tc.literalRank], Rank: tc.literalRank})
			RegisterPluginTopicWithSource("a", "b", "", "qualified body", "", nil, SourceInfo{Tier: map[int]string{4: "project", 3: "user"}[tc.qualifiedRank], Rank: tc.qualifiedRank})
			for _, query := range []struct{ name, owner, body string }{
				{"a:b", tc.wantOwner, tc.wantBody},
				{"literal:a:b", "literal", "literal body"},
				{"b", "a", "qualified body"},
			} {
				r, ok := Resolve(query.name, "", nil)
				if !ok || r.Provenance.Owner != query.owner || r.Content != query.body {
					t.Fatalf("resolve %q: found=%v owner=%q body=%q; want owner=%q body=%q", query.name, ok, r.Provenance.Owner, r.Content, query.owner, query.body)
				}
			}
		})
	}
}
