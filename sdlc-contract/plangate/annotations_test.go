package plangate

import (
	"math"
	"slices"
	"strconv"
	"testing"
)

func TestTaskIDGrammar(t *testing.T) {
	for _, tc := range []struct {
		id    string
		valid bool
	}{
		{"12", true},
		{"5f1a82be04c9d031", true},
		{"0000000000000012", true},
		{"0000000000000000", true},
		{strconv.FormatInt(math.MaxInt64, 10), true},
		{strconv.FormatUint(uint64(math.MaxInt64)+1, 10), false},
		{"0", false},
		{"012", false},
		{"+12", false},
		{"-12", false},
		{"1_2", false},
		{"0x12", false},
		{"5F1a82be04c9d031", false},
		{"１２", false},
		{"", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			got := ParseAnnotations("[[requires: "+tc.id+"]]", "")
			if tc.valid {
				want := []Reference{{Kind: Requires, TargetTaskID: tc.id}}
				if len(got.Issues) != 0 || !slices.Equal(got.References, want) {
					t.Fatalf("valid ID %q parsed as %+v", tc.id, got)
				}
			} else if len(got.References) != 0 || len(got.Issues) != 1 {
				t.Fatalf("invalid ID %q parsed as %+v", tc.id, got)
			}
		})
	}
}

func TestAnnotationFieldsAndRecovery(t *testing.T) {
	description := "[[ \trequires \t: 12 \t]]\r\n[[plan-role: capstone]] [[bad: [[follows-from: 12]]\n[[requires: 9"
	ac := "[[requires: 12]] [[plan-role: capstone]] [[plan-role: integration]]\n[[Requires: 12]] [[plan-role: Capstone]]"
	got := ParseAnnotations(description, ac)
	wantReferences := []Reference{{Kind: Requires, TargetTaskID: "12"}, {Kind: FollowsFrom, TargetTaskID: "12"}}
	wantIssues := []AnnotationIssue{
		{Field: "description", Line: 2}, {Field: "description", Line: 3},
		{Field: "acceptance criteria", Line: 2}, {Field: "acceptance criteria", Line: 2},
	}
	if !slices.Equal(got.References, wantReferences) ||
		!slices.Equal(got.Roles, []Role{Capstone, Integration}) || !slices.Equal(got.Issues, wantIssues) {
		t.Fatalf("parsed annotations = %+v", got)
	}
}

func TestAnnotationWhitespace(t *testing.T) {
	for _, text := range []string{
		"[[re quires: 2]]", "[[requires: 1 2]]", "[[requires:\n2]]",
		"[[requires:\u00a02]]", "[[requires: 2\r]]", "[[requires]]", "[[related: 2]]",
	} {
		t.Run(text, func(t *testing.T) {
			got := ParseAnnotations(text, "]"+"]")
			if len(got.Issues) != 1 || len(got.References) != 0 || len(got.Roles) != 0 {
				t.Fatalf("parsed annotations = %+v", got)
			}
		})
	}
}

func TestAnnotationCodeBoundaries(t *testing.T) {
	text := "``prefix ` [[bad]] [[requires: 7]] `` [[requires: 1]]\n" +
		"   ~~~~text\r\n[[bad]]\r\n~~~\r\n~~~~still code\r\n[[requires: 7]]\r\n~~~~~ \t\r\n" +
		"[[requires: 2]] [[requires: `literal` 8]]\n" +
		"`unmatched [[requires: 3]]\n```\n[[requires: 7]]"
	got := ParseAnnotations(text, "[[requires: 4]]")
	want := []Reference{
		{Kind: Requires, TargetTaskID: "1"}, {Kind: Requires, TargetTaskID: "2"},
		{Kind: Requires, TargetTaskID: "3"}, {Kind: Requires, TargetTaskID: "4"},
	}
	if !slices.Equal(got.References, want) || !slices.Equal(got.Issues, []AnnotationIssue{{Field: "description", Line: 8}}) {
		t.Fatalf("parsed annotations = %+v", got)
	}
}

func TestReleaseLabelIDsMatchMembershipCues(t *testing.T) {
	text := "Release: 9\r\nRelease:\t2\nRelease: 9\nRelease: Backlog\n" +
		"Release: 2 (planned)\nRelease: \u00a02\nRelease: \"2\"\n> Release: 2\nRelease: `2`\n" +
		"````\nRelease: 3\n```\nRelease: 4\n````\nRelease: 1"
	if got := ReleaseLabelIDs(text); !slices.Equal(got, []string{"1", "2", "9"}) {
		t.Fatalf("release labels = %v", got)
	}
	for _, id := range []string{"1", "2", "9"} {
		graph := Graph{ReleaseID: "r", ReleaseIDsKnown: true, KnownReleaseIDs: []string{id}}
		label := "Release: " + id
		if got := staleMembershipCue("~~~\nRelease: "+id+"\n~~~\n"+label, graph); got != label {
			t.Errorf("resolved label %s produced cue %q, want %q", id, got, label)
		}
	}
	for _, id := range []string{"3", "4", "2 (planned)", "`2`", "\"2\""} {
		graph := Graph{ReleaseID: "r", ReleaseIDsKnown: true, KnownReleaseIDs: []string{id}}
		fencedOrMalformed := "Release: 2 (planned)\nRelease: `2`\nRelease: \"2\"\n~~~\nRelease: 3\nRelease: 4\n~~~"
		if got := staleMembershipCue(fencedOrMalformed, graph); got != "" {
			t.Errorf("literal or malformed label %s produced cue %q", id, got)
		}
	}
}
