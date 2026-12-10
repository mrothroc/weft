package plugin

import (
	"strings"
	"testing"
)

func TestValidateSemver_Valid(t *testing.T) {
	valid := []string{"1.0.0", "0.1.0", "10.20.30", "1.0.0-beta.1", "1.0.0+build.123", "1.0.0-rc.1+build.456"}
	for _, v := range valid {
		if err := ValidateSemver(v); err != nil {
			t.Errorf("ValidateSemver(%q) unexpected error: %v", v, err)
		}
	}
}

func TestValidateSemver_Invalid(t *testing.T) {
	invalid := []string{"1.0", "1", "v1.0.0", "1.0.0.0", "abc", "", "01.2.3", "1.02.3", "1.2.03"}
	for _, v := range invalid {
		if err := ValidateSemver(v); err == nil {
			t.Errorf("ValidateSemver(%q) expected error, got nil", v)
		}
	}
}

func TestCompareSemver(t *testing.T) {
	tests := []struct {
		name    string
		a       string
		b       string
		want    int
		wantErr bool
	}{
		{
			name: "newer numeric segment",
			a:    "1.10.0",
			b:    "1.9.0",
			want: 1,
		},
		{
			name: "equal",
			a:    "1.2.3",
			b:    "1.2.3",
			want: 0,
		},
		{
			name: "older numeric segment",
			a:    "1.9.0",
			b:    "1.10.0",
			want: -1,
		},
		{
			name: "release newer than prerelease",
			a:    "1.0.0",
			b:    "1.0.0-rc.1",
			want: 1,
		},
		{
			name: "alpha older than beta",
			a:    "1.0.0-alpha",
			b:    "1.0.0-beta",
			want: -1,
		},
		{
			name: "build metadata ignored",
			a:    "1.2.3+build1",
			b:    "1.2.3+build2",
			want: 0,
		},
		{
			name:    "invalid input",
			a:       "not-a-version",
			b:       "1.2.3",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := CompareSemver(tt.a, tt.b)
			if tt.wantErr {
				if err == nil {
					t.Fatal("CompareSemver expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("CompareSemver unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("CompareSemver(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestValidateDepVersion_Valid(t *testing.T) {
	valid := []string{"1.0.0", ">=1.0.0", ">1.0.0", "=1.0.0", "<2.0.0", "<=1.5.0", ">=1.0.0-beta.1"}
	for _, v := range valid {
		if err := ValidateDepVersion(v); err != nil {
			t.Errorf("ValidateDepVersion(%q) unexpected error: %v", v, err)
		}
	}
}

func TestValidateDepVersion_Range(t *testing.T) {
	_, _, err := ParseDepVersion(">=1.0.0 <2.0.0")
	if err == nil {
		t.Fatal("expected error for range expression")
	}
	if !strings.Contains(err.Error(), "range") {
		t.Errorf("error should mention range, got: %v", err)
	}
}

func TestValidateDepVersion_SpacedOperator(t *testing.T) {
	if err := ValidateDepVersion(">= 1.0.0"); err != nil {
		t.Fatalf("ValidateDepVersion unexpected error: %v", err)
	}

	op, ver, err := ParseDepVersion(">= 1.0.0")
	if err != nil {
		t.Fatalf("ParseDepVersion unexpected error: %v", err)
	}
	if op != ">=" {
		t.Errorf("operator = %q, want %q", op, ">=")
	}
	if ver != "1.0.0" {
		t.Errorf("version = %q, want %q", ver, "1.0.0")
	}
}

func TestValidateDepVersion_LeadingZero(t *testing.T) {
	if err := ValidateDepVersion(">=01.0.0"); err == nil {
		t.Fatal("ValidateDepVersion expected error, got nil")
	}
	if err := ValidateSemver("01.2.3"); err == nil {
		t.Fatal("ValidateSemver expected error, got nil")
	}
}

func TestParseDepVersion_DefaultOperator(t *testing.T) {
	op, ver, err := ParseDepVersion("1.0.0")
	if err != nil {
		t.Fatalf("ParseDepVersion: %v", err)
	}
	if op != "=" {
		t.Errorf("operator = %q, want %q", op, "=")
	}
	if ver != "1.0.0" {
		t.Errorf("version = %q, want %q", ver, "1.0.0")
	}
}

func TestParseDepVersion_ExplicitOperator(t *testing.T) {
	op, ver, err := ParseDepVersion(">=1.0.0")
	if err != nil {
		t.Fatalf("ParseDepVersion: %v", err)
	}
	if op != ">=" {
		t.Errorf("operator = %q, want %q", op, ">=")
	}
	if ver != "1.0.0" {
		t.Errorf("version = %q, want %q", ver, "1.0.0")
	}
}
