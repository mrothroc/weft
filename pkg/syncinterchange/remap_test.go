package syncinterchange

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestInterchange_RoundTripCompleteness(t *testing.T) {
	env := buildCompletenessGraph("")

	data, err := Marshal(env)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	decoded, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	got, maps, err := Remap(decoded, func(_ EntityType, sourceID string) (string, error) {
		return "t-" + sourceID, nil
	})
	if err != nil {
		t.Fatalf("Remap: %v", err)
	}

	want := buildCompletenessGraph("t-")

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remapped envelope mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
	if decoded.Tasks[0].ReleaseSourceID != "rel-1" {
		t.Fatalf("Remap mutated input task release ref: got %q", decoded.Tasks[0].ReleaseSourceID)
	}

	if maps.Flat["task-1"] != "t-task-1" {
		t.Fatalf("Flat[task-1] = %q, want t-task-1", maps.Flat["task-1"])
	}
	if maps.ByType[EntityTask]["task-1"] != "t-task-1" {
		t.Fatalf("ByType[task][task-1] = %q, want t-task-1", maps.ByType[EntityTask]["task-1"])
	}
	if maps.ByType[EntityKnowledge]["knowledge-1"] != "t-knowledge-1" {
		t.Fatalf("ByType[knowledge][knowledge-1] = %q, want t-knowledge-1", maps.ByType[EntityKnowledge]["knowledge-1"])
	}
	if maps.ByType[EntityReleaseDependency]["reldep-1"] != "t-reldep-1" {
		t.Fatalf("ByType[release_dependency][reldep-1] = %q, want t-reldep-1", maps.ByType[EntityReleaseDependency]["reldep-1"])
	}

	t.Run("content mutation fails equality", func(t *testing.T) {
		mutated := buildCompletenessGraph("t-")
		mutated.Escalations[0].Answer = ""
		if reflect.DeepEqual(got, mutated) {
			t.Fatal("DeepEqual unexpectedly passed after clearing escalation answer")
		}
	})

	t.Run("ref mutation fails equality", func(t *testing.T) {
		mutated := buildCompletenessGraph("t-")
		mutated.Tasks[0].ReleaseSourceID = "rel-1"
		if reflect.DeepEqual(got, mutated) {
			t.Fatal("DeepEqual unexpectedly passed after reverting task release ref to source id")
		}
	})
}

func buildCompletenessGraph(prefix string) Envelope {
	reviewedAt := time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC).UTC()
	dueDate := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC).UTC()
	completedAt := time.Date(2026, 6, 9, 12, 30, 0, 0, time.UTC).UTC()
	resolvedAt := time.Date(2026, 6, 9, 13, 0, 0, 0, time.UTC).UTC()
	workLogCreatedAt := time.Date(2026, 6, 9, 14, 0, 0, 0, time.UTC).UTC()
	escalationCreatedAt := time.Date(2026, 6, 9, 15, 0, 0, 0, time.UTC).UTC()

	p := func(id string) string {
		return applyPrefix(prefix, id)
	}

	return Envelope{
		Version: Version,
		Projects: []Project{{
			SourceID:    p("proj-1"),
			Name:        "Portable Project",
			Description: "Full graph fixture",
			Status:      "active",
			Priority:    "high",
			ProcessName: "software-engineering",
		}},
		Releases: []Release{
			{
				SourceID:        p("rel-1"),
				ProjectSourceID: p("proj-1"),
				Name:            "Release One",
				Description:     "Primary release",
				Status:          "planned",
				Labels:          []string{"team:core", "risk:low"},
				ReviewedAt:      ptrTime(reviewedAt),
				SourceSHA:       "abc123",
			},
			{
				SourceID:        p("rel-2"),
				ProjectSourceID: p("proj-1"),
				Name:            "Release Two",
				Description:     "Dependency release",
				Status:          "planned",
				Labels:          []string{"team:platform"},
				SourceSHA:       "def456",
			},
		},
		Epics: []Epic{{
			SourceID:           p("epic-1"),
			ProjectSourceID:    p("proj-1"),
			Name:               "Epic One",
			Description:        "Portable epic",
			Status:             "active",
			Priority:           8,
			DueDate:            ptrTime(dueDate),
			AcceptanceCriteria: "Epic acceptance",
		}},
		Journeys: []Journey{
			{
				SourceID:     p("journey-1"),
				EpicSourceID: p("epic-1"),
				Name:         "Journey One",
				Description:  "Linked journey",
				Status:       "active",
				Priority:     7,
				DueDate:      ptrTime(dueDate),
			},
			{
				SourceID:     p("journey-2"),
				EpicSourceID: p(""),
				Name:         "Journey Without Epic",
				Description:  "Empty optional ref stays empty",
				Status:       "active",
				Priority:     3,
			},
		},
		Tasks: []Task{
			{
				SourceID:           p("task-1"),
				ProjectSourceID:    p("proj-1"),
				EpicSourceID:       p("epic-1"),
				JourneySourceID:    p("journey-1"),
				ReleaseSourceID:    p("rel-1"),
				Title:              "Task One",
				Description:        "Linked task",
				AcceptanceCriteria: "Task acceptance",
				Status:             "completed",
				Priority:           "high",
				AssignedTo:         "agent-a",
				EstimatedHours:     4.5,
				CompletedAt:        ptrTime(completedAt),
			},
			{
				SourceID:        p("task-2"),
				ProjectSourceID: p("proj-1"),
				EpicSourceID:    p(""),
				JourneySourceID: p(""),
				ReleaseSourceID: p(""),
				Title:           "Task Two",
				Description:     "Task with empty optional refs",
				Status:          "todo",
				Priority:        "medium",
				AssignedTo:      "agent-b",
				EstimatedHours:  2,
			},
		},
		Designs: []Design{{
			SourceID:     p("design-1"),
			TaskSourceID: p("task-1"),
			Content:      "Design content",
			Status:       "approved",
			ReviewedAt:   ptrTime(reviewedAt),
		}},
		Decisions: []Decision{
			{
				SourceID:        p("decision-1"),
				ProjectSourceID: p("proj-1"),
				Title:           "Decision One",
				Description:     "Decision description",
				DecisionType:    "technical",
				Status:          "superseded",
				SupersededBy:    p("decision-2"),
				Rationale:       "Because it is portable",
				Alternatives:    []string{"A", "B"},
				DecidedBy:       "human",
				ImpactLevel:     "high",
				Confidence:      0.92,
			},
			{
				SourceID:        p("decision-2"),
				ProjectSourceID: p("proj-1"),
				Title:           "Decision Two",
				DecisionType:    "technical",
				Status:          "approved",
				DecidedBy:       "agent",
			},
		},
		Knowledge: []KnowledgeRelationship{{
			SourceID:     p("knowledge-1"),
			FromSourceID: p("decision-1"),
			FromType:     EntityDecision,
			ToSourceID:   p("task-1"),
			ToType:       EntityTask,
			RelationType: "influences",
			Description:  "Decision influences task",
		}},
		WorkLogs: []WorkLog{{
			SourceID:     p("worklog-1"),
			TaskSourceID: p("task-1"),
			AgentName:    "agent-a",
			EventType:    "progress",
			Summary:      "Implemented the task",
			CreatedAt:    workLogCreatedAt,
		}},
		Escalations: []Escalation{{
			SourceID:       p("escalation-1"),
			TaskSourceID:   p("task-1"),
			Question:       "Which option?",
			Options:        []string{"ship", "hold"},
			Metadata:       map[string]string{"severity": "medium"},
			ResolvedAt:     ptrTime(resolvedAt),
			Answer:         "ship",
			ExecutorName:   "codex",
			ContextSummary: "Escalation context",
			CreatedAt:      escalationCreatedAt,
		}},
		TaskDependencies: []TaskDependency{{
			SourceID:              p("taskdep-1"),
			TaskSourceID:          p("task-1"),
			DependsOnTaskSourceID: p("task-2"),
		}},
		ReleaseDependencies: []ReleaseDependency{{
			SourceID:                 p("reldep-1"),
			ReleaseSourceID:          p("rel-1"),
			DependsOnReleaseSourceID: p("rel-2"),
		}},
	}
}

func applyPrefix(prefix, id string) string {
	if id == "" {
		return ""
	}
	return prefix + id
}

func TestRemapErrorPaths(t *testing.T) {
	mintErr := errors.New("mint failed")
	defaultMint := func(_ EntityType, sourceID string) (string, error) {
		return "t-" + sourceID, nil
	}

	tests := []struct {
		name    string
		env     Envelope
		mint    MintFunc
		wantErr error
	}{
		{
			name: "mint returns error",
			env: Envelope{
				Version:  Version,
				Projects: []Project{{SourceID: "proj-1", Name: "Project"}},
			},
			mint: func(_ EntityType, _ string) (string, error) {
				return "", mintErr
			},
			wantErr: mintErr,
		},
		{
			name: "duplicate source id within type",
			env: Envelope{
				Version: Version,
				Projects: []Project{
					{SourceID: "proj-1", Name: "Project One"},
					{SourceID: "proj-1", Name: "Project Duplicate"},
				},
			},
			mint:    defaultMint,
			wantErr: ErrDuplicateSourceID,
		},
		{
			name: "dangling non-empty ref",
			env: Envelope{
				Version: Version,
				Tasks: []Task{{
					SourceID:        "task-1",
					ProjectSourceID: "missing-project",
					Title:           "Task",
				}},
			},
			mint:    defaultMint,
			wantErr: ErrDanglingRef,
		},
		{
			name: "unknown knowledge endpoint type",
			env: Envelope{
				Version: Version,
				Knowledge: []KnowledgeRelationship{{
					SourceID:     "knowledge-1",
					FromSourceID: "decision-1",
					FromType:     EntityType("bogus"),
					ToSourceID:   "task-1",
					ToType:       EntityTask,
				}},
			},
			mint:    defaultMint,
			wantErr: ErrUnknownEntityType,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Remap(tt.env, tt.mint)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Remap error = %v, want errors.Is %v", err, tt.wantErr)
			}
		})
	}
}

func ptrTime(t time.Time) *time.Time {
	return &t
}
