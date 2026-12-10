package main

import "testing"

// TestWalker_AuthLeakage_ProviderSessionKeys_Fails is the boundary test: a
// concrete identity-provider session shape leaking into a
// core-scanned production file must be rejected. The neutral auth contract
// (core/auth) owns only opaque token/tenant/membership primitives; the
// provider name is plugin-owned vocabulary. Covers the string-literal,
// comment, and JSON-tag leak vectors.
func TestWalker_AuthLeakage_ProviderSessionKeys_Fails(t *testing.T) {
	for _, provider := range []string{"auth0", "okta", "cognito", "workos", "saml"} {
		provider := provider
		t.Run(provider+"/string-literal", func(t *testing.T) {
			src := "package fixture\n\nfunc P() string { return \"" + provider + " session\" }\n"
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) == 0 {
				t.Fatalf("expected a violation for provider-specific auth string %q, got none", provider)
			}
		})
		t.Run(provider+"/comment", func(t *testing.T) {
			src := "package fixture\n\n// " + provider + " session refresh logic.\nfunc P() {}\n"
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) == 0 {
				t.Fatalf("expected a violation for provider-specific auth comment %q, got none", provider)
			}
		})
		t.Run(provider+"/json-tag", func(t *testing.T) {
			src := "package fixture\n\ntype Session struct {\n\tToken string `json:\"" + provider + "_token\"`\n}\n"
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) == 0 {
				t.Fatalf("expected a violation for provider-specific auth json tag %q_token, got none", provider)
			}
		})
	}
}

// TestWalker_AuthLeakage_ProviderIdentifier_Fails guards the identifier leak
// vector the string/comment checks miss: a CamelCase type name carrying a
// provider must be rejected (e.g. type Auth0Session struct{}).
func TestWalker_AuthLeakage_ProviderIdentifier_Fails(t *testing.T) {
	src := `package fixture

type Auth0Session struct{}
`
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected a violation for provider-specific auth type name, got none")
	}
}

// TestWalker_AuthLeakage_AnonymousStructVar_Fails covers a top-level var
// declaring an anonymous struct type without an initializer — the field/tag
// still belongs to a declared core type and must be inspected.
func TestWalker_AuthLeakage_AnonymousStructVar_Fails(t *testing.T) {
	src := "package fixture\n\nvar session struct {\n\tToken string `json:\"okta_token\"`\n}\n"
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected a violation for anonymous-struct-var auth json tag, got none")
	}
}

// TestWalker_AuthLeakage_SDLCUserRoleEnum_Fails is the boundary test for the
// SDLC user-role enum class: a role taxonomy belongs to the
// SDLC plugin, not the neutral core auth contract.
func TestWalker_AuthLeakage_SDLCUserRoleEnum_Fails(t *testing.T) {
	src := `package fixture

const RoleDeveloper = "role_developer"
`
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected a violation for SDLC user-role enum, got none")
	}
}

// TestWalker_AuthLeakage_TenantIDField_Forbidden locks in the post-v10 rule:
// TenantID is now a forbidden struct field name in core packages.
// Session.TenantID and Credential.TenantID were removed in v10 as part of the
// cloud-specific field extraction; any re-addition must be caught here.
func TestWalker_AuthLeakage_TenantIDField_Forbidden(t *testing.T) {
	src := "package fixture\n\ntype Session struct {\n\tTenantID string `json:\"tenant_id\"`\n}\n"
	dir := writeTempFile(t, "bad.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, v := range got {
		if v.kind == "forbidden-field" && v.name == "TenantID" {
			found = true
		}
	}
	if !found {
		t.Fatalf("TenantID struct field must be flagged as forbidden-field, got %d violation(s): %+v", len(got), got)
	}
}

// TestWalker_AuthLeakage_FunctionBodyLocal_NotFlagged locks in the scope
// decision: checkAuthLeakageNames inspects only top-level declarations,
// struct fields, and JSON tags — never function-body locals. A local
// variable name is not a re-leak of a provider session shape. (The provider
// term in a string literal would still be caught by the semantic-string
// check; this test isolates the identifier-name path via a bare local.)
func TestWalker_AuthLeakage_FunctionBodyLocal_NotFlagged(t *testing.T) {
	src := `package fixture

func F() {
	auth0Client := 1
	_ = auth0Client
}
`
	dir := writeTempFile(t, "ok.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	for _, v := range got {
		if v.kind == "forbidden-auth-leakage" {
			t.Fatalf("function-body local must not be flagged as auth leakage, got %+v", v)
		}
	}
}
