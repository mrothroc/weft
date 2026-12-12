package humandecision

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestValidateOptionKey(t *testing.T) {
	for _, key := range []string{"a", "0", "key-1.ok_yes", strings.Repeat("x", 64)} {
		if !ValidateOptionKey(key) {
			t.Errorf("rejected %q", key)
		}
	}
	for _, key := range []string{"", "@", "_first", "a\n", "space key", "é", strings.Repeat("x", 65)} {
		if ValidateOptionKey(key) {
			t.Errorf("accepted %q", key)
		}
	}
}

type probe struct{ failures []string }

func (*probe) Helper() {}
func (p *probe) Fatalf(format string, args ...any) {
	p.failures = append(p.failures, fmt.Sprintf(format, args...))
}
func (p *probe) Run(_ string, fn func(*probe)) bool { fn(p); return len(p.failures) == 0 }

type alteredEvidence map[string]Observation

func (a alteredEvidence) Observe(_ ConformanceT, s Scenario) Observation { return a[s.ID] }

func TestConformanceRequiresEvidence(t *testing.T) {
	p := &probe{}
	RunConformance(p, nil)
	if len(p.failures) == 0 {
		t.Fatal("accepted nil adapter")
	}
	var ids []string
	for _, tc := range cases() {
		ids = append(ids, tc.id)
	}
	if !slices.Equal(ids, strings.Fields("version create invalid scoped-list bad-answer wait-answer wait-timeout replay conflict race cancel knowledge run protected-run legacy interrupted")) {
		t.Fatalf("wrong case IDs: %v", ids)
	}
	for _, id := range []string{"create", "wait-answer", "knowledge", "replay", "run"} {
		a := alteredEvidence{}
		for _, tc := range cases() {
			a[tc.id] = tc.want
		}
		v := a[id]
		switch id {
		case "create":
			v = Observation{}
		case "wait-answer":
			v.AwaitOption = "first"
		case "knowledge":
			v.Linked = false
		case "replay":
			v.AuditCount++
		case "run":
			v.RedirectCount++
		}
		a[id] = v
		p = &probe{}
		RunConformance(p, a)
		if len(p.failures) != 1 || !strings.HasPrefix(p.failures[0], id+":") {
			t.Errorf("missed corrupted %s evidence: %v", id, p.failures)
		}
	}
}
