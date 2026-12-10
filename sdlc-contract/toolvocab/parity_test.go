package toolvocab

import (
	"slices"
	"strings"
	"testing"
)

func TestUpdateFieldComparatorRejectsOneSidedChange(t *testing.T) {
	local, hosted := updateFieldFixture(Local), updateFieldFixture(Hosted)
	if err := CompareUpdateFields(local, hosted); err != nil {
		t.Fatal(err)
	}
	hosted["update"] = append(hosted["update"], "unilateral_field")
	if !slices.Contains(hosted["update"], "unilateral_field") || slices.Contains(local["update"], "unilateral_field") {
		t.Fatal("mutation did not change only the hosted input")
	}
	err := CompareUpdateFields(local, hosted)
	if err == nil || !strings.Contains(err.Error(), `hosted provider unexpected "unilateral_field"`) {
		t.Fatalf("want a named one-sided refusal, got %v", err)
	}
	t.Logf("mutant refused: %v", err)
	hosted["update"] = hosted["update"][:len(hosted["update"])-1]
	if err := CompareUpdateFields(local, hosted); err != nil {
		t.Fatal(err)
	}
	t.Log("restored inputs pass")
}

func updateFieldFixture(provider Provider) map[string][]string {
	out := map[string][]string{}
	for action, keys := range sharedUpdates {
		out[action] = slices.Clone(keys)
		for _, a := range updateAllowances[action] {
			if a.Provider == provider {
				out[action] = append(out[action], a.Key)
			}
		}
	}
	return out
}

func TestTaskReadComparatorRejectsOneSidedRename(t *testing.T) {
	local := ReadKeys{
		GetRecord:    []string{"id", "name", "claimed_at", "claimed_by"},
		ListRecord:   []string{"id", "name", "claimed_at", "claimed_by", "wsjf_status"},
		ListEnvelope: []string{"items", "pagination"},
		Pagination:   []string{"count", "limit"},
	}
	hosted := ReadKeys{
		GetEnvelope:  []string{"action", "success", "task", "task_integrity"},
		GetRecord:    []string{"id", "name", "claimed_at", "claimed_by"},
		ListRecord:   []string{"id", "name", "claimed_at", "claimed_by"},
		ListEnvelope: []string{"tasks", "pagination"},
		Pagination:   []string{"returned", "limit"},
	}
	if err := CompareTaskReads(local, hosted); err != nil {
		t.Fatal(err)
	}
	index := slices.Index(hosted.GetRecord, "name")
	if index < 0 {
		t.Fatal("mutation target missing")
	}
	hosted.GetRecord[index] = "renamed_name"
	err := CompareTaskReads(local, hosted)
	if err == nil || !strings.Contains(err.Error(), `weft-local and hosted provider tasks get record: only hosted provider has "renamed_name"`) {
		t.Fatalf("want a named provider/key difference, got %v", err)
	}
	t.Logf("mutant refused: %v", err)
	hosted.GetRecord[index] = "name"
	if err := CompareTaskReads(local, hosted); err != nil {
		t.Fatal(err)
	}
	t.Log("restored inputs pass")
}
