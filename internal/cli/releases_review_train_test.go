package cli

import "testing"

func TestNormalizeCLITrainLabel(t *testing.T) {
	tests := []struct {
		name  string
		label string
		want  string
	}{
		{name: "empty", label: " ", want: ""},
		{name: "bare", label: "review-ux", want: "train:review-ux"},
		{name: "prefixed", label: "train:review-ux", want: "train:review-ux"},
		{name: "trimmed", label: " review-ux ", want: "train:review-ux"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeCLITrainLabel(tt.label); got != tt.want {
				t.Fatalf("normalizeCLITrainLabel(%q) = %q, want %q", tt.label, got, tt.want)
			}
		})
	}
}

func TestReviewTrainConcurrencyFromEnvAndClamp(t *testing.T) {
	t.Setenv("WEFT_REVIEW_TRAIN_CONCURRENCY", "7")
	if got := reviewTrainConcurrencyFromEnv(3); got != 7 {
		t.Fatalf("env concurrency = %d, want 7", got)
	}

	t.Setenv("WEFT_REVIEW_TRAIN_CONCURRENCY", "not-a-number")
	if got := reviewTrainConcurrencyFromEnv(3); got != 3 {
		t.Fatalf("invalid env concurrency = %d, want fallback 3", got)
	}

	t.Setenv("WEFT_REVIEW_TRAIN_CONCURRENCY", "")
	if got := reviewTrainConcurrencyFromEnv(4); got != 4 {
		t.Fatalf("missing env concurrency = %d, want fallback 4", got)
	}

	if got := clampReviewTrainConcurrency(0); got != 1 {
		t.Fatalf("clamp low = %d, want 1", got)
	}
	if got := clampReviewTrainConcurrency(12); got != 10 {
		t.Fatalf("clamp high = %d, want 10", got)
	}
	if got := clampReviewTrainConcurrency(5); got != 5 {
		t.Fatalf("clamp middle = %d, want 5", got)
	}
}
