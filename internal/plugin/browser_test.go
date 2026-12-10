package plugin

import "testing"

func TestValidateBrowserURL(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{name: "https ok", url: "https://app.example.com/login?state=abc", wantErr: false},
		{name: "http ok", url: "http://127.0.0.1:8080/callback", wantErr: false},
		{name: "file scheme rejected", url: "file:///etc/passwd", wantErr: true},
		{name: "javascript scheme rejected", url: "javascript:alert(1)", wantErr: true},
		{name: "leading dash rejected", url: "-malicious-flag", wantErr: true},
		{name: "empty rejected", url: "", wantErr: true},
		{name: "no host rejected", url: "https:///path-only", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBrowserURL(tc.url)
			if tc.wantErr && err == nil {
				t.Fatalf("validateBrowserURL(%q) = nil, want error", tc.url)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validateBrowserURL(%q) = %v, want nil", tc.url, err)
			}
		})
	}
}
