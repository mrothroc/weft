package executortest

import (
	"os"
	"testing"
	"time"
)

func TestTimeout(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want time.Duration
	}{
		{
			name: "default unset caps base times default scale",
			want: 20 * time.Second,
		},
		{
			name: "invalid env uses default",
			env:  "not-a-number",
			want: 20 * time.Second,
		},
		{
			name: "scale below cap",
			env:  "0.5",
			want: 2500 * time.Millisecond,
		},
		{
			name: "scale above cap",
			env:  "100",
			want: 20 * time.Second,
		},
		{
			name: "zero uses default",
			env:  "0",
			want: 20 * time.Second,
		},
		{
			name: "negative uses default",
			env:  "-1",
			want: 20 * time.Second,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "default unset caps base times default scale" {
				t.Setenv("WEFT_TEST_TIMEOUT_SCALE", "")
				if err := os.Unsetenv("WEFT_TEST_TIMEOUT_SCALE"); err != nil {
					t.Fatalf("unsetting WEFT_TEST_TIMEOUT_SCALE: %v", err)
				}
			} else {
				t.Setenv("WEFT_TEST_TIMEOUT_SCALE", tc.env)
			}

			if got := Timeout(); got != tc.want {
				t.Fatalf("Timeout() = %v, want %v", got, tc.want)
			}
		})
	}
}
