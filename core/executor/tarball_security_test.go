package executor

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestValidateTarballURI_EmptyURI(t *testing.T) {
	policy := &SecurityPolicy{
		AllowNetwork:     true,
		EgressAllowlist:  []string{"8.8.8.8", "example.com"},
		MaxExecutionTime: 15 * time.Minute,
	}
	err := ValidateTarballURI("", policy)
	if err == nil {
		t.Fatal("expected error for empty URI")
	}
	if !strings.Contains(err.Error(), "empty") {
		t.Errorf("error should mention empty, got: %v", err)
	}
}

func TestValidateTarballURI_NilPolicy(t *testing.T) {
	// Nil policy defaults to AllowNetwork=false, should reject.
	err := ValidateTarballURI("https://example.com/workspace.tar.gz", nil)
	if err == nil {
		t.Fatal("expected error with nil policy (defaults to network disabled)")
	}
	if !strings.Contains(err.Error(), "network access is disabled") {
		t.Errorf("error should mention network disabled, got: %v", err)
	}
}

func TestValidateTarballURI_NetworkDisabled(t *testing.T) {
	policy := &SecurityPolicy{
		AllowNetwork:     false,
		MaxExecutionTime: 15 * time.Minute,
	}
	err := ValidateTarballURI("https://example.com/workspace.tar.gz", policy)
	if err == nil {
		t.Fatal("expected error when AllowNetwork is false")
	}
	if !strings.Contains(err.Error(), "network access is disabled") {
		t.Errorf("error should mention network disabled, got: %v", err)
	}
}

func TestValidateTarballURI_SchemeValidation(t *testing.T) {
	policy := &SecurityPolicy{
		AllowNetwork:     true,
		EgressAllowlist:  []string{"8.8.8.8", "example.com"},
		MaxExecutionTime: 15 * time.Minute,
	}

	tests := []struct {
		name    string
		uri     string
		wantErr bool
		errMsg  string
	}{
		{
			name:    "https allowed",
			uri:     "https://8.8.8.8/workspace.tar.gz",
			wantErr: false,
		},
		{
			name:    "http rejected",
			uri:     "http://example.com/workspace.tar.gz",
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "ftp rejected",
			uri:     "ftp://example.com/workspace.tar.gz",
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "file rejected",
			uri:     "file:///etc/passwd",
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "gopher rejected",
			uri:     "gopher://example.com/",
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "empty scheme rejected",
			uri:     "://example.com/workspace.tar.gz",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTarballURI(tc.uri, policy)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for URI %q", tc.uri)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for URI %q: %v", tc.uri, err)
			}
			if tc.wantErr && tc.errMsg != "" && !strings.Contains(err.Error(), tc.errMsg) {
				t.Errorf("error should contain %q, got: %v", tc.errMsg, err)
			}
		})
	}
}

func TestValidateTarballURI_PrivateCIDR_IPLiterals(t *testing.T) {
	policy := &SecurityPolicy{
		AllowNetwork:     true,
		EgressAllowlist:  []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "::1"},
		MaxExecutionTime: 15 * time.Minute,
	}

	privateIPs := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
	}

	for _, ip := range privateIPs {
		t.Run(ip, func(t *testing.T) {
			uri := "https://" + ip + "/workspace.tar.gz"
			err := ValidateTarballURI(uri, policy)
			if err == nil {
				t.Fatalf("expected error for private IP %s", ip)
			}
			if !strings.Contains(err.Error(), "private IP") {
				t.Errorf("error should mention private IP, got: %v", err)
			}
		})
	}

	// IPv6 loopback
	t.Run("ipv6_loopback", func(t *testing.T) {
		uri := "https://[::1]/workspace.tar.gz"
		err := ValidateTarballURI(uri, policy)
		if err == nil {
			t.Fatal("expected error for IPv6 loopback")
		}
		if !strings.Contains(err.Error(), "private IP") {
			t.Errorf("error should mention private IP, got: %v", err)
		}
	})
}

func TestValidateTarballURI_Allowlist(t *testing.T) {
	t.Run("host in allowlist passes", func(t *testing.T) {
		policy := &SecurityPolicy{
			AllowNetwork:     true,
			EgressAllowlist:  []string{"storage.googleapis.com"},
			MaxExecutionTime: 15 * time.Minute,
		}
		// This will pass scheme and allowlist checks but may fail DNS.
		// We only test that the allowlist check itself passes.
		err := ValidateTarballURI("https://storage.googleapis.com/bucket/ws.tar.gz", policy)
		// The function should either succeed or fail on DNS, not on allowlist.
		if err != nil && strings.Contains(err.Error(), "not in egress allowlist") {
			t.Fatalf("host should be in allowlist, got: %v", err)
		}
	})

	t.Run("host not in allowlist rejected", func(t *testing.T) {
		policy := &SecurityPolicy{
			AllowNetwork:     true,
			EgressAllowlist:  []string{"allowed.example.com"},
			MaxExecutionTime: 15 * time.Minute,
		}
		err := ValidateTarballURI("https://evil.example.com/workspace.tar.gz", policy)
		if err == nil {
			t.Fatal("expected error for host not in allowlist")
		}
		if !strings.Contains(err.Error(), "not in egress allowlist") {
			t.Errorf("error should mention allowlist, got: %v", err)
		}
	})
}

func TestValidateTarballURI_NoHostname(t *testing.T) {
	policy := &SecurityPolicy{
		AllowNetwork:     true,
		EgressAllowlist:  []string{""},
		MaxExecutionTime: 15 * time.Minute,
	}
	err := ValidateTarballURI("https:///workspace.tar.gz", policy)
	if err == nil {
		t.Fatal("expected error for URI with no hostname")
	}
	if !strings.Contains(err.Error(), "no hostname") {
		t.Errorf("error should mention no hostname, got: %v", err)
	}
}

func TestIsPrivateIP(t *testing.T) {
	tests := []struct {
		ip      string
		private bool
	}{
		{"127.0.0.1", true},
		{"127.255.255.255", true},
		{"10.0.0.0", true},
		{"10.255.255.255", true},
		{"172.16.0.0", true},
		{"172.31.255.255", true},
		{"172.32.0.0", false},
		{"192.168.0.0", true},
		{"192.168.255.255", true},
		{"169.254.169.254", true},
		{"8.8.8.8", false},
		{"1.1.1.1", false},
		{"::1", true},
	}

	for _, tc := range tests {
		t.Run(tc.ip, func(t *testing.T) {
			ip := net.ParseIP(tc.ip)
			if ip == nil {
				t.Fatalf("failed to parse IP %s", tc.ip)
			}
			got := isPrivateIP(ip)
			if got != tc.private {
				t.Errorf("isPrivateIP(%s) = %v, want %v", tc.ip, got, tc.private)
			}
		})
	}
}

func TestTarballProvisioner_RejectsPrivateURI(t *testing.T) {
	// Default policy has AllowNetwork=false, so any URI is rejected.
	p := NewTarballProvisioner(DefaultSecurityPolicy())
	ctx := context.Background()

	_, err := p.Provision(ctx, ProvisionOpts{
		Mode:         ModeTarball,
		WorkspaceURI: "https://10.0.0.1/workspace.tar.gz",
		TaskID:       "test-security",
	})
	if err == nil {
		t.Fatal("expected error for private URI with default policy")
	}
	if !strings.Contains(err.Error(), "tarball URI validation failed") {
		t.Errorf("error should mention validation failure, got: %v", err)
	}
}

func TestTarballProvisioner_RejectsHTTP(t *testing.T) {
	policy := SecurityPolicy{
		AllowNetwork:     true,
		EgressAllowlist:  []string{"example.com"},
		MaxExecutionTime: 15 * time.Minute,
	}
	p := NewTarballProvisioner(policy)
	ctx := context.Background()

	_, err := p.Provision(ctx, ProvisionOpts{
		Mode:         ModeTarball,
		WorkspaceURI: "http://example.com/workspace.tar.gz",
		TaskID:       "test-http",
	})
	if err == nil {
		t.Fatal("expected error for HTTP URI")
	}
	if !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("error should mention scheme not allowed, got: %v", err)
	}
}

func TestTarballProvisioner_RejectsNotInAllowlist(t *testing.T) {
	policy := SecurityPolicy{
		AllowNetwork:     true,
		EgressAllowlist:  []string{"allowed.example.com"},
		MaxExecutionTime: 15 * time.Minute,
	}
	p := NewTarballProvisioner(policy)
	ctx := context.Background()

	_, err := p.Provision(ctx, ProvisionOpts{
		Mode:         ModeTarball,
		WorkspaceURI: "https://evil.example.com/workspace.tar.gz",
		TaskID:       "test-allowlist",
	})
	if err == nil {
		t.Fatal("expected error for host not in allowlist")
	}
	if !strings.Contains(err.Error(), "not in egress allowlist") {
		t.Errorf("error should mention allowlist, got: %v", err)
	}
}

func TestSSRFSafeClient_RejectsPrivateIPs(t *testing.T) {
	client := ssrfSafeClient(5 * time.Second)

	// Start a listener on loopback to have something to connect to.
	// The client should reject the connection before completing it
	// because 127.0.0.1 is a private IP.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("network listener unavailable: %v", err)
	}
	defer ln.Close()

	addr := ln.Addr().String()
	_, port, _ := net.SplitHostPort(addr)

	// Use an IP literal URL so DNS resolves to 127.0.0.1.
	url := "https://127.0.0.1:" + port + "/workspace.tar.gz"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}

	_, err = client.Do(req)
	if err == nil {
		t.Fatal("expected error connecting to private IP, got nil")
	}
	if !strings.Contains(err.Error(), "private IP") {
		t.Errorf("error should mention private IP, got: %v", err)
	}
}

func TestSSRFSafeClient_RejectsPrivateIPv6(t *testing.T) {
	client := ssrfSafeClient(5 * time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// [::1] is IPv6 loopback, a private address.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://[::1]:9999/workspace.tar.gz", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}

	_, err = client.Do(req)
	if err == nil {
		t.Fatal("expected error connecting to private IPv6, got nil")
	}
	if !strings.Contains(err.Error(), "private IP") {
		t.Errorf("error should mention private IP, got: %v", err)
	}
}

func TestSSRFSafeClient_RejectsMetadataIP(t *testing.T) {
	client := ssrfSafeClient(5 * time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 169.254.169.254 is the cloud metadata endpoint, which is in the
	// link-local range blocked by privateCIDRs.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://169.254.169.254:443/latest/meta-data/", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}

	_, err = client.Do(req)
	if err == nil {
		t.Fatal("expected error connecting to metadata IP, got nil")
	}
	if !strings.Contains(err.Error(), "private IP") {
		t.Errorf("error should mention private IP, got: %v", err)
	}
}

func TestNewTarballProvisioner_WiresPolicy(t *testing.T) {
	policy := SecurityPolicy{
		AllowNetwork:     true,
		EgressAllowlist:  []string{"myhost.example.com"},
		MaxExecutionTime: 10 * time.Minute,
	}
	p := NewTarballProvisioner(policy)
	tp, ok := p.(*tarballProvisioner)
	if !ok {
		t.Fatal("NewTarballProvisioner should return *tarballProvisioner")
	}
	if !tp.policy.AllowNetwork {
		t.Error("policy.AllowNetwork should be true")
	}
	if len(tp.policy.EgressAllowlist) != 1 || tp.policy.EgressAllowlist[0] != "myhost.example.com" {
		t.Errorf("policy.EgressAllowlist = %v, want [myhost.example.com]", tp.policy.EgressAllowlist)
	}
}
