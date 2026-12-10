package releases

import (
	"reflect"
	"testing"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestCharacterization_ValidStatusesExactSet(t *testing.T) {
	// E2: the shared handler no longer owns a hardcoded catalog; the
	// predicate is injected. The local generated model still pins the
	// exact status set and order the shared handler receives locally.
	want := []string{"planned", "in_progress", "deployed", "cancelled", "archived"}
	if got := weftlocalmodel.ReleaseStatuses(); !reflect.DeepEqual(got, want) {
		t.Fatalf("model.ReleaseStatuses() = %#v, want %#v", got, want)
	}
	if statusArchived != "archived" {
		t.Fatalf("statusArchived = %q, want archived", statusArchived)
	}
	if statusPlanned != "planned" {
		t.Fatalf("statusPlanned = %q, want planned", statusPlanned)
	}
}

func TestCharacterization_IsValidStatusExactMatch(t *testing.T) {
	h := &Handler{IsValidStatus: weftlocalmodel.IsReleaseStatus}
	tests := []struct {
		status string
		want   bool
	}{
		{status: "planned", want: true},
		{status: "in_progress", want: true},
		{status: "deployed", want: true},
		{status: "cancelled", want: true},
		{status: "archived", want: true},
		{status: "done", want: false},
		{status: "active", want: false},
		{status: "completed", want: false},
		{status: "Planned", want: false},
		{status: " planned", want: false},
		{status: "DEPLOYED", want: false},
		{status: "", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.status, func(t *testing.T) {
			got, err := h.statusValid(tc.status)
			if err != nil {
				t.Fatalf("statusValid(%q): %v", tc.status, err)
			}
			if got != tc.want {
				t.Fatalf("statusValid(%q) = %v, want %v", tc.status, got, tc.want)
			}
			if got := weftlocalmodel.IsReleaseStatus(tc.status); got != tc.want {
				t.Fatalf("model.IsReleaseStatus(%q) = %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

func TestCharacterization_ModelReleaseStatusesAcceptedBySharedHandler(t *testing.T) {
	h := &Handler{IsValidStatus: weftlocalmodel.IsReleaseStatus}
	statuses := weftlocalmodel.ReleaseStatuses()
	want := []string{"planned", "in_progress", "deployed", "cancelled", "archived"}
	if !reflect.DeepEqual(statuses, want) {
		t.Fatalf("model.ReleaseStatuses() = %#v, want %#v", statuses, want)
	}
	for _, status := range statuses {
		ok, err := h.statusValid(status)
		if err != nil {
			t.Fatalf("statusValid(%q): %v", status, err)
		}
		if !ok {
			t.Fatalf("model.ReleaseStatuses() contains %q, but shared handler rejects it", status)
		}
	}
}
