package executor

import "testing"

func TestVerbosity_String(t *testing.T) {
	tests := []struct {
		v    Verbosity
		want string
	}{
		{VerbosityDefault, "default"},
		{VerbosityVerbose, "verbose"},
		{VerbosityQuiet, "quiet"},
		{Verbosity(99), "unknown"},
	}
	for _, tt := range tests {
		if got := tt.v.String(); got != tt.want {
			t.Errorf("Verbosity(%d).String() = %q, want %q", tt.v, got, tt.want)
		}
	}
}

func TestParseVerbosity(t *testing.T) {
	tests := []struct {
		input string
		want  Verbosity
	}{
		{"default", VerbosityDefault},
		{"verbose", VerbosityVerbose},
		{"quiet", VerbosityQuiet},
		{"", VerbosityDefault},
		{"unknown", VerbosityDefault},
	}
	for _, tt := range tests {
		if got := ParseVerbosity(tt.input); got != tt.want {
			t.Errorf("ParseVerbosity(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}
