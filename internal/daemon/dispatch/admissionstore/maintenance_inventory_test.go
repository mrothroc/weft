package admissionstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance"
)

func TestAdmissionMaintenanceInventoryOriginalRowsAndPages(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	input := candidate()
	original := []byte(" \n{\"original\": \"frozen\"} \n")
	input.FrozenRequest = original
	record, _, err := s.Resolve(t.Context(), input, func() string { return "retained-run" })
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := s.CaptureMaintenanceInventory(t.Context(), "source")
	if err != nil {
		t.Fatal(err)
	}
	schema, dataset, total, clear := inventory.Facts()
	if schema == "" || dataset == "" || total == 0 || !clear {
		t.Fatal("incomplete source inventory", schema, dataset, total, clear)
	}
	found := false
	seen := map[uint64]bool{}
	for offset := uint64(0); offset < total; offset++ {
		payload, err := inventory.Page(offset, 1)
		if err != nil {
			t.Fatal(err)
		}
		page, err := maintenance.DecodeSourceRows(payload)
		if err != nil || len(page.Records) != 1 || page.Ordinals[0] != offset || seen[offset] {
			t.Fatal("invalid stable page", page, err)
		}
		seen[offset] = true
		if page.RecordFormats[0] != "admission-row-v1" {
			continue
		}
		var row struct {
			RunID  string `json:"run_id"`
			Frozen []byte `json:"frozen_request"`
		}
		if err := json.Unmarshal(page.Records[0], &row); err != nil {
			t.Fatal(err)
		}
		if row.RunID != record.Run.RunID || !bytes.Equal(row.Frozen, original) {
			t.Fatal("frozen admission changed", row)
		}
		found = true
	}
	if !found {
		t.Fatal("admission missing from owner capsule")
	}
	if _, err := inventory.Page(0, 0); !errors.Is(err, ErrConflict) {
		t.Fatal("unbounded page accepted", err)
	}
	// Later source changes cannot alter an already captured immutable inventory.
	next := candidate()
	next.Key = "next"
	next.SessionRef = "next-session"
	if _, _, err := s.Resolve(t.Context(), next, func() string { return "next-run" }); err != nil {
		t.Fatal(err)
	}
	_, same, totalAfter, _ := inventory.Facts()
	if same != dataset || totalAfter != total {
		t.Fatal("captured inventory followed a live store")
	}
	fresh, err := s.CaptureMaintenanceInventory(t.Context(), "source")
	if err != nil {
		t.Fatal(err)
	}
	_, changed, _, _ := fresh.Facts()
	if changed == dataset {
		t.Fatal("source drift was invisible")
	}
}
