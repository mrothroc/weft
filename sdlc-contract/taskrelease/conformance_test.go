package taskrelease_test

import (
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/sdlc-contract/taskrelease"
)

type permissiveProvider struct{}

func (permissiveProvider) Observe(_ taskrelease.ConformanceT, _ taskrelease.Scenario) taskrelease.Observation {
	return taskrelease.Observation{IsMember: true}
}

type conformanceReport struct{ failure string }

func (*conformanceReport) Helper() {}
func (r *conformanceReport) Fatalf(format string, args ...any) {
	r.failure = fmt.Sprintf(format, args...)
}

func TestConformanceRejectsPermissiveProvider(t *testing.T) {
	var report conformanceReport
	taskrelease.RunConformance(&report, permissiveProvider{})
	if !strings.Contains(report.failure, "active create needs approval") {
		t.Fatalf("shared driver failed to detect missing admission: %s", report.failure)
	}
}
