package worker

import (
	"strings"
	"testing"
)

func TestWorkerLeaseAdmissionRefusesUnsupportedProcessGroups(t *testing.T) {
	if err := checkProcessGroupAdmission(false); err == nil || !strings.Contains(err.Error(), "process-group") {
		t.Fatalf("non-Unix admission did not fail closed: %v", err)
	}
	if err := checkProcessGroupAdmission(true); err != nil {
		t.Fatal(err)
	}
}
