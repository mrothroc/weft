package sdlccontract

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
)

const (
	planReviewScoringSnippetPath = "workflows/snippets/plan_review_scoring.yaml"
	planReviewBeginPrefix        = "# BEGIN gen-plan-review-scoring"
	planReviewEndPrefix          = "# END gen-plan-review-scoring"
)

func TestPlanReviewScoringSnippetParity(t *testing.T) {
	softwareEngineering := readPlanReviewRegion(t, "software-engineering")
	releaseLifecycle := readPlanReviewRegion(t, "release-lifecycle")

	if !bytes.Equal(softwareEngineering, releaseLifecycle) {
		t.Fatalf("plan_review generated regions differ:\nsoftware-engineering:\n%s\nrelease-lifecycle:\n%s", softwareEngineering, releaseLifecycle)
	}

	snippet, err := os.ReadFile(planReviewScoringSnippetPath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", planReviewScoringSnippetPath, err)
	}
	if !bytes.Equal(softwareEngineering, snippet) {
		t.Fatalf("plan_review generated region differs from %s:\nregion:\n%ssnippet:\n%s", planReviewScoringSnippetPath, softwareEngineering, snippet)
	}

	if _, err := fs.Stat(FS(), planReviewScoringSnippetPath); err == nil {
		t.Fatalf("FS() unexpectedly embeds %q", planReviewScoringSnippetPath)
	}

	wantNames := []string{"design-lifecycle", "escalation-lifecycle", "release-lifecycle", "software-engineering"}
	if got := Names(); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("Names() = %v, want %v", got, wantNames)
	}
}

func readPlanReviewRegion(t *testing.T, name string) []byte {
	t.Helper()

	data, err := Read(name)
	if err != nil {
		t.Fatalf("Read(%q): %v", name, err)
	}

	region, err := markerDelimitedRegion(data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return region
}

func markerDelimitedRegion(data []byte) ([]byte, error) {
	lines := bytes.SplitAfter(data, []byte("\n"))
	begin := -1
	end := -1
	beginCount := 0
	endCount := 0

	for idx, line := range lines {
		trimmed := strings.TrimSpace(string(line))
		switch {
		case strings.HasPrefix(trimmed, planReviewBeginPrefix):
			beginCount++
			if begin == -1 {
				begin = idx
			}
		case strings.HasPrefix(trimmed, planReviewEndPrefix):
			endCount++
			if end == -1 {
				end = idx
			}
		}
	}

	if beginCount != 1 || endCount != 1 {
		return nil, markerCountError(beginCount, endCount)
	}
	if begin >= end {
		return nil, fmt.Errorf("BEGIN marker must appear before END marker")
	}

	return bytes.Join(lines[begin+1:end], nil), nil
}

func markerCountError(beginCount, endCount int) error {
	return fmt.Errorf("expected exactly one BEGIN and one END marker, got BEGIN=%d END=%d", beginCount, endCount)
}
