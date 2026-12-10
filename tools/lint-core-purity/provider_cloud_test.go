package main

import "testing"

// provider_cloud_test.go is the boundary suite for the provider/cloud
// vocabulary guard. The neutral host routes to provider/cloud backends through
// the daemon component protocol and plugin seams; it must never OWN
// provider/cloud identifiers, struct fields, JSON tags, or the two unambiguous
// GCP product proper-nouns (gcs, Cloud Run) in prose. Each leak shape is
// asserted fail-when-present AND pass-when-absent so the rule is proven, not
// merely present.

// hasProviderCloudViolation reports whether got contains a provider/cloud
// finding (the ownership-vector kind or a semantic string/comment naming a
// provider-cloud prose term).
func hasProviderCloudViolation(got []violation) bool {
	for _, v := range got {
		switch v.kind {
		case "forbidden-provider-cloud", "forbidden-string", "forbidden-comment":
			return true
		}
	}
	return false
}

// TestWalker_ProviderCloud_CommentLeak covers the comment leak vector: a core
// comment naming a GCP product proper-noun (gcs / Cloud Run) is a leak; the
// neutral rewording is clean.
func TestWalker_ProviderCloud_CommentLeak(t *testing.T) {
	leaks := []string{
		"// downloads the patch from gcs via a signed url\nfunc P() {}\n",
		"// EphemeralSandboxWorker runs as a Cloud Run job\nfunc P() {}\n",
	}
	for _, body := range leaks {
		dir := writeTempFile(t, "bad.go", "package fixture\n\n"+body)
		got, err := lint(dir)
		if err != nil {
			t.Fatalf("lint: %v", err)
		}
		if !hasProviderCloudViolation(got) {
			t.Fatalf("expected a provider/cloud comment violation for %q, got %+v", body, got)
		}
	}

	clean := "package fixture\n\n// downloads the patch via a signed url\nfunc P() {}\n"
	dir := writeTempFile(t, "ok.go", clean)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("neutral comment must pass, got %d violation(s): %+v", len(got), got)
	}
}

// TestWalker_ProviderCloud_FieldAndJSONTagLeak covers the ownership vector:
// provider/cloud identifiers, struct field names, and JSON tags mean core OWNS
// the concept and are rejected; the neutral shape is clean.
func TestWalker_ProviderCloud_FieldAndJSONTagLeak(t *testing.T) {
	leaks := []string{
		"type Client struct {\n\tBase string `json:\"bff_url\"`\n}\n",
		"type RuntimeConfig struct {\n\tC2URL string\n}\n",
		"type Profile struct {\n\tCloudWorker bool\n}\n",
		"type Contract struct {\n\tPatchPolicy string `json:\"patch_policy\"`\n}\n",
		"type Lease struct {\n\tToken string `json:\"delegated_token\"`\n}\n",
	}
	for _, body := range leaks {
		dir := writeTempFile(t, "bad.go", "package fixture\n\n"+body)
		got, err := lint(dir)
		if err != nil {
			t.Fatalf("lint: %v", err)
		}
		found := false
		for _, v := range got {
			if v.kind == "forbidden-provider-cloud" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected a forbidden-provider-cloud violation for %q, got %+v", body, got)
		}
	}

	clean := "package fixture\n\ntype Client struct {\n\tBase string `json:\"base_url\"`\n}\n"
	dir := writeTempFile(t, "ok.go", clean)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("neutral struct must pass, got %d violation(s): %+v", len(got), got)
	}
}

// TestWalker_ProviderCloud_StringLeak covers the string/error leak vector: a
// returned error/string naming a GCP product proper-noun is a leak; the neutral
// message is clean.
func TestWalker_ProviderCloud_StringLeak(t *testing.T) {
	leaks := []string{
		"func P() string { return \"gcs object missing\" }\n",
		"func P() string { return \"cloud run job failed\" }\n",
	}
	for _, body := range leaks {
		dir := writeTempFile(t, "bad.go", "package fixture\n\n"+body)
		got, err := lint(dir)
		if err != nil {
			t.Fatalf("lint: %v", err)
		}
		if !hasProviderCloudViolation(got) {
			t.Fatalf("expected a provider/cloud string violation for %q, got %+v", body, got)
		}
	}

	clean := "package fixture\n\nfunc P() string { return \"object missing\" }\n"
	dir := writeTempFile(t, "ok.go", clean)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("neutral string must pass, got %d violation(s): %+v", len(got), got)
	}
}

// TestWalker_ProviderCloud_NeutralProseAndTenant_NotFlagged locks in the
// ownership-vs-prose design decision: C2/BFF/cloud-worker are enforced only in
// the ownership vectors, never in free prose (core legitimately documents the
// provider boundary it routes to), and bare "tenant" remains a neutral
// auth.Session primitive. A future broadening that breaks this boundary must
// fail here.
func TestWalker_ProviderCloud_NeutralProseAndTenant_NotFlagged(t *testing.T) {
	src := "package fixture\n\n" +
		"// core routes to the C2 backend owned by the plugin; the BFF dashboard\n" +
		"// renders events, and work dispatches to local or cloud workers.\n" +
		"type Session struct {\n\tTenant string\n}\n"
	dir := writeTempFile(t, "neutral.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("neutral provider-boundary prose and bare Tenant field must pass, got %d violation(s): %+v", len(got), got)
	}
}
