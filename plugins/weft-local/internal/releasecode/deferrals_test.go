package releasecode

import (
	"strings"
	"testing"
)

func TestCriteriaNameTest(t *testing.T) {
	for _, tc := range []struct {
		criteria, name string
		want           bool
	}{
		{"Add TestExample.", "TestExample", true},
		{"Add pkg.TestExample/subcase.", "pkg.TestExample/subcase", true},
		{"Add TestExample/subcase.", "TestExample", false},
		{"Add TestExampleOther.", "TestExample", false},
		{"Add testExample.", "TestExample", false},
		{"Run `reject partial write`.", "reject partial write", true},
		{"Test: reject partial write", "reject partial write", true},
		{"Run reject partial write.", "reject partial write", false},
		{" ", "TestExample", false},
	} {
		got, err := CriteriaNameTest(tc.criteria, tc.name)
		if err != nil || got != tc.want {
			t.Errorf("criteria %q, name %q = %v, %v, want %v", tc.criteria, tc.name, got, err, tc.want)
		}
	}
	if _, err := CriteriaNameTest(string([]byte{0xff}), "TestExample"); err == nil {
		t.Fatal("invalid criteria encoding admitted")
	}
}

func TestDecodeFindingsReferencesBindRowOrdinalAndContent(t *testing.T) {
	const finding = `{"severity":"HIGH","category":"Testing","message":"test needed"}`
	raw := "[" + finding + ",  " + finding + "]"
	f, err := DecodeFindings("review", raw)
	if err != nil {
		t.Fatal(err)
	}
	hash := Hash([]byte(finding))
	if len(f) != 2 || f[0].Ref != "v1:review:1:"+hash || f[1].Ref != "v1:review:2:"+hash {
		t.Fatalf("unexpected finding identities: %+v", f)
	}
	reviewedAgain, err := DecodeFindings("next", raw)
	if err != nil || reviewedAgain[0].Ref != "v1:next:1:"+hash {
		t.Fatalf("unexpected new review identities: %+v, %v", reviewedAgain, err)
	}
	for _, raw := range []string{"null", "[null]", "[{}]", "[" + strings.Replace(finding, `"severity":"HIGH"`, `"severity":"CRITICAL","Severity":"HIGH"`, 1) + "]"} {
		if _, err := DecodeFindings("review", raw); err == nil {
			t.Errorf("malformed review findings admitted: %s", raw)
		}
	}
}
