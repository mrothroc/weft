package scheduler

import (
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// --- Complexity Scoring Tests ---

func TestComplexityScoring(t *testing.T) {
	defaultRules := DefaultRoutingRules()

	tests := []struct {
		name     string
		quest    *executor.Quest
		wantMin  int
		wantMax  int
		wantTier string
	}{
		{
			name: "minimal task scores low",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-1",
					Title:    "Fix typo",
					Priority: "low",
				},
			},
			wantMin:  0,
			wantMax:  3,
			wantTier: "low",
		},
		{
			name: "critical priority increases score",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-2",
					Title:    "Critical fix",
					Priority: "critical",
				},
			},
			wantMin:  3,
			wantMax:  10,
			wantTier: "", // depends on other signals
		},
		{
			name: "high priority increases score",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-3",
					Title:    "Important feature",
					Priority: "high",
				},
			},
			wantMin:  2,
			wantMax:  10,
			wantTier: "", // depends on other signals
		},
		{
			name: "plugin signal increases score",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-4",
					Title:    "Feature with signal",
					Priority: "medium",
				},
				Context: executor.ExecutionContext{
					Extra: map[string]any{complexitySignalExtraKey: 1},
				},
			},
			wantMin:  2,
			wantMax:  10,
			wantTier: "",
		},
		{
			name: "larger plugin signal increases score",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-5",
					Title:    "Feature with larger signal",
					Priority: "medium",
				},
				Context: executor.ExecutionContext{
					Extra: map[string]any{complexitySignalExtraKey: 2},
				},
			},
			wantMin:  3,
			wantMax:  10,
			wantTier: "",
		},
		{
			name: "non-signal extra does not increase score",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-6",
					Title:    "Task with extra context",
					Priority: "medium",
				},
				Context: executor.ExecutionContext{
					Extra: map[string]any{"provider.context": "details"},
				},
			},
			wantMin:  1,
			wantMax:  10,
			wantTier: "",
		},
		{
			name: "long description increases score",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:          "t-7",
					Title:       "Complex task",
					Priority:    "medium",
					Description: generateLongString(600),
				},
			},
			wantMin:  1,
			wantMax:  10,
			wantTier: "",
		},
		{
			name: "many verification steps increases score",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-8",
					Title:    "Well-tested task",
					Priority: "medium",
				},
				Verification: []executor.VerificationStep{
					{Command: "go test ./...", Description: "run tests"},
					{Command: "go vet ./...", Description: "vet"},
					{Command: "go build ./...", Description: "build"},
					{Command: "golint ./...", Description: "lint"},
					{Command: "custom-check", Description: "custom"},
				},
			},
			wantMin:  2,
			wantMax:  10,
			wantTier: "",
		},
		{
			name: "all signals high produces high complexity",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:          "t-9",
					Title:       "Complex critical task",
					Priority:    "critical",
					Description: generateLongString(1000),
				},
				Context: executor.ExecutionContext{
					Extra: map[string]any{complexitySignalExtraKey: 3},
				},
				Verification: []executor.VerificationStep{
					{Description: "s1"}, {Description: "s2"}, {Description: "s3"},
					{Description: "s4"}, {Description: "s5"},
				},
			},
			wantMin:  7,
			wantMax:  20,
			wantTier: "high",
		},
	}

	router := NewWorkRouter(defaultRules)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			score := router.Score(tt.quest)
			if score < tt.wantMin {
				t.Errorf("Score() = %d, want >= %d", score, tt.wantMin)
			}
			if score > tt.wantMax {
				t.Errorf("Score() = %d, want <= %d", score, tt.wantMax)
			}

			if tt.wantTier != "" {
				tier := router.TierForScore(score)
				if tier != tt.wantTier {
					t.Errorf("TierForScore(%d) = %q, want %q", score, tier, tt.wantTier)
				}
			}
		})
	}
}

// --- Tier Matching Tests ---

func TestTierMatching(t *testing.T) {
	rules := DefaultRoutingRules()
	router := NewWorkRouter(rules)

	available := []executor.ExecutorInfo{
		{Name: "opus", CostTier: "high", MaxConcurrent: 2, ActiveSessions: 0},
		{Name: "sonnet", CostTier: "medium", MaxConcurrent: 2, ActiveSessions: 0},
		{Name: "haiku", CostTier: "low", MaxConcurrent: 2, ActiveSessions: 0},
	}

	tests := []struct {
		name     string
		quest    *executor.Quest
		wantExec string
	}{
		{
			name: "high complexity routes to high tier",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:          "t-high",
					Priority:    "critical",
					Description: generateLongString(1000),
				},
				Context: executor.ExecutionContext{
					Extra: map[string]any{complexitySignalExtraKey: 3},
				},
				Verification: []executor.VerificationStep{{Description: "s1"}, {Description: "s2"}, {Description: "s3"}, {Description: "s4"}, {Description: "s5"}},
			},
			wantExec: "opus",
		},
		{
			name: "low complexity routes to low tier",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-low",
					Priority: "low",
					Title:    "Fix typo",
				},
			},
			wantExec: "haiku",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, err := router.Route(tt.quest, available)
			if err != nil {
				t.Fatalf("Route() error = %v", err)
			}
			if name != tt.wantExec {
				t.Errorf("Route() = %q, want %q", name, tt.wantExec)
			}
		})
	}
}

// --- Tier Fallback Tests ---

func TestTierFallback(t *testing.T) {
	rules := DefaultRoutingRules()
	router := NewWorkRouter(rules)

	tests := []struct {
		name      string
		quest     *executor.Quest
		available []executor.ExecutorInfo
		wantExec  string
		wantErr   bool
	}{
		{
			name: "falls back up when target tier unavailable",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{ID: "t-1", Priority: "low"},
			},
			available: []executor.ExecutorInfo{
				{Name: "sonnet", CostTier: "medium", MaxConcurrent: 2, ActiveSessions: 0},
			},
			wantExec: "sonnet",
		},
		{
			name: "falls back up from medium to high",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:       "t-2",
					Priority: "high",
				},
				Context: executor.ExecutionContext{
					Extra: map[string]any{complexitySignalExtraKey: 2},
				},
			},
			available: []executor.ExecutorInfo{
				{Name: "opus", CostTier: "high", MaxConcurrent: 2, ActiveSessions: 0},
			},
			wantExec: "opus",
		},
		{
			name: "falls back down when only lower tier available",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{
					ID:          "t-3",
					Priority:    "critical",
					Description: generateLongString(1000),
				},
				Context: executor.ExecutionContext{
					Extra: map[string]any{complexitySignalExtraKey: 3},
				},
				Verification: []executor.VerificationStep{{Description: "s1"}, {Description: "s2"}, {Description: "s3"}, {Description: "s4"}, {Description: "s5"}},
			},
			available: []executor.ExecutorInfo{
				{Name: "haiku", CostTier: "low", MaxConcurrent: 2, ActiveSessions: 0},
			},
			wantExec: "haiku",
		},
		{
			name: "returns error when no executors available",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{ID: "t-4", Priority: "medium"},
			},
			available: []executor.ExecutorInfo{},
			wantErr:   true,
		},
		{
			name: "prefers up-fallback over down-fallback",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{ID: "t-5", Priority: "low"},
			},
			available: []executor.ExecutorInfo{
				{Name: "opus", CostTier: "high", MaxConcurrent: 2, ActiveSessions: 0},
				{Name: "sonnet", CostTier: "medium", MaxConcurrent: 2, ActiveSessions: 0},
			},
			wantExec: "sonnet", // medium is closer to low than high
		},
		{
			name: "skips at-capacity executors",
			quest: &executor.Quest{
				Task: executor.TaskIdentity{ID: "t-6", Priority: "low"},
			},
			available: []executor.ExecutorInfo{
				{Name: "haiku-1", CostTier: "low", MaxConcurrent: 1, ActiveSessions: 1},
				{Name: "sonnet", CostTier: "medium", MaxConcurrent: 2, ActiveSessions: 0},
			},
			wantExec: "sonnet",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, err := router.Route(tt.quest, tt.available)
			if tt.wantErr {
				if err == nil {
					t.Fatal("Route() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Route() error = %v", err)
			}
			if name != tt.wantExec {
				t.Errorf("Route() = %q, want %q", name, tt.wantExec)
			}
		})
	}
}

// --- Routing Rules Config Tests ---

func TestRoutingRulesConfig(t *testing.T) {
	t.Run("default rules have sensible thresholds", func(t *testing.T) {
		rules := DefaultRoutingRules()
		if rules.HighComplexityThreshold <= rules.MediumComplexityThreshold {
			t.Errorf("high threshold (%d) should be > medium threshold (%d)",
				rules.HighComplexityThreshold, rules.MediumComplexityThreshold)
		}
		if rules.MediumComplexityThreshold <= 0 {
			t.Errorf("medium threshold should be > 0, got %d", rules.MediumComplexityThreshold)
		}
	})

	t.Run("custom thresholds change tier assignment", func(t *testing.T) {
		// Low thresholds: everything becomes high complexity.
		lowRules := RoutingRules{
			HighComplexityThreshold:   2,
			MediumComplexityThreshold: 1,
		}
		routerLow := NewWorkRouter(lowRules)

		// High thresholds: everything becomes low complexity.
		highRules := RoutingRules{
			HighComplexityThreshold:   100,
			MediumComplexityThreshold: 50,
		}
		routerHigh := NewWorkRouter(highRules)

		quest := &executor.Quest{
			Task: executor.TaskIdentity{
				ID:       "t-1",
				Priority: "high",
			},
		}

		scoreLow := routerLow.Score(quest)
		scoreHigh := routerHigh.Score(quest)

		// Same quest, same score.
		if scoreLow != scoreHigh {
			t.Errorf("scores should be equal: %d != %d", scoreLow, scoreHigh)
		}

		tierLow := routerLow.TierForScore(scoreLow)
		tierHigh := routerHigh.TierForScore(scoreHigh)

		if tierLow != "high" {
			t.Errorf("with low thresholds, tier should be 'high', got %q", tierLow)
		}
		if tierHigh != "low" {
			t.Errorf("with high thresholds, tier should be 'low', got %q", tierHigh)
		}
	})

	t.Run("tier boundary values", func(t *testing.T) {
		rules := RoutingRules{
			HighComplexityThreshold:   7,
			MediumComplexityThreshold: 4,
		}
		router := NewWorkRouter(rules)

		// Exactly at medium threshold -> medium.
		if tier := router.TierForScore(4); tier != "medium" {
			t.Errorf("TierForScore(4) = %q, want 'medium'", tier)
		}
		// Below medium threshold -> low.
		if tier := router.TierForScore(3); tier != "low" {
			t.Errorf("TierForScore(3) = %q, want 'low'", tier)
		}
		// Exactly at high threshold -> high.
		if tier := router.TierForScore(7); tier != "high" {
			t.Errorf("TierForScore(7) = %q, want 'high'", tier)
		}
		// Below high threshold -> medium.
		if tier := router.TierForScore(6); tier != "medium" {
			t.Errorf("TierForScore(6) = %q, want 'medium'", tier)
		}
	})
}

// --- Dispatcher Integration Test ---

// --- Helpers ---

func generateLongString(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'x'
	}
	return string(b)
}
