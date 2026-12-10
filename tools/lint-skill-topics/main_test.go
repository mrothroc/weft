package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractTopics(t *testing.T) {
	cases := []struct {
		name string
		line string
		want []string
	}{
		{
			name: "quoted",
			line: `run weft docs topic="release-planning" first`,
			want: []string{"release-planning"},
		},
		{
			name: "bare",
			line: `run weft docs topic=release-planning first`,
			want: []string{"release-planning"},
		},
		{
			name: "inline code",
			line: "run `weft docs topic=agent-supervision` first",
			want: []string{"agent-supervision"},
		},
		{
			name: "ellipsis placeholder ignored",
			line: `run weft docs topic=... first`,
		},
		{
			name: "angle placeholder ignored",
			line: `run weft docs topic=<name> first`,
		},
		{
			name: "uppercase ignored",
			line: `run weft docs topic=Foo first`,
		},
		{
			name: "topic without docs ignored",
			line: `set topic=release-planning in prose`,
		},
		{
			name: "trailing comma boundary",
			line: "call `weft docs topic=release-planning`, then plan",
			want: []string{"release-planning"},
		},
		{
			name: "trailing period boundary",
			line: `run weft docs topic=agent-supervision.`,
			want: []string{"agent-supervision"},
		},
		{
			name: "closing paren boundary",
			line: `(weft docs topic=task-lifecycle) for details`,
			want: []string{"task-lifecycle"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractTopics(tc.line)
			if len(got) != len(tc.want) {
				t.Fatalf("extractTopics(%q) = %#v, want %#v", tc.line, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("extractTopics(%q)[%d] = %q, want %q (full=%#v)", tc.line, i, got[i], tc.want[i], got)
				}
			}
		})
	}
}

func TestScanFile_RegisteredTopicPasses(t *testing.T) {
	root, rel := writeSkillFile(t, "good.md", "Run `weft docs topic=release-planning` first.\n")
	vs, err := scanFile(root, rel, registeredTopics())
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("registered topic should pass, got %+v", vs)
	}
}

func TestScanFile_UnregisteredTopicViolates(t *testing.T) {
	root, rel := writeSkillFile(t, "bad.md", "Run `weft docs topic=not-a-real-topic` first.\n")
	vs, err := scanFile(root, rel, registeredTopics())
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("violations = %d, want 1: %+v", len(vs), vs)
	}
	if vs[0].topic != "not-a-real-topic" {
		t.Fatalf("topic = %q, want not-a-real-topic", vs[0].topic)
	}
	if !strings.Contains(vs[0].file, "bad.md") {
		t.Fatalf("violation file = %q, want it to name bad.md", vs[0].file)
	}
}

func TestScanFile_AbsolutePathUnregisteredTopicViolates(t *testing.T) {
	root, rel := writeSkillFile(t, "absolute.md", "Run `weft docs topic=not-a-real-topic` first.\n")
	abs := filepath.Join(root, rel)
	vs, err := scanFile(".", abs, registeredTopics())
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 {
		t.Fatalf("violations = %d, want 1: %+v", len(vs), vs)
	}
	if vs[0].topic != "not-a-real-topic" {
		t.Fatalf("topic = %q, want not-a-real-topic", vs[0].topic)
	}
	if vs[0].file != abs {
		t.Fatalf("violation file = %q, want absolute path %q", vs[0].file, abs)
	}
}

func writeSkillFile(t *testing.T, name, content string) (string, string) {
	t.Helper()
	root := t.TempDir()
	rel := filepath.Join("skills", name)
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, rel
}
