package capstones

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestBF1Capstone is the release capstone for "Bug fixes 1". One arm per
// user-facing fix, each asserting only at the CLI/MCP boundary or on the
// stored evidence row.
func TestBF1Capstone(t *testing.T) {
	host := e2eutil.ResolveCapstoneBinary(t)
	e2eutil.AttributeBinary(t, host.Binary)
	t.Run("secret_names_policy2", func(t *testing.T) {
		bf1SecretNames(t, host.Binary)
	})
	t.Run("unscoped_scoped_would_veto", func(t *testing.T) {
		bf1UnscopedVeto(t, host.Binary)
	})
}

// bf1SecretNames drives a release-scoped review over secret NAME references
// (fix 44ff76383 / policy "2"): the review records no HIGH/CRITICAL and the
// static adapter digest binds policy "2". A real-looking credential literal
// in a later commit still vetoes, proving the rule is value-based.
func bf1SecretNames(t *testing.T, binary string) {
	f := e2eutil.NewCLIFixture(t, binary)
	p := f.Project(t)
	bf1CommitGit(t, f, map[string]string{"secrets.tf": bf1SecretNamesContent})
	release := e2eutil.ExtractID(t, f.Run(t, "releases", "create", "--project-id", p, "--name", "BF1 secret names", "--status", "in_progress", "--labels", "repo:"+filepath.Base(f.Root)).Out)

	scoped := f.Object(t, "code", "review", "--project-id", p, "--release-id", release, "--code-files", `["secrets.tf"]`, "--root", f.Root, "--guidance", "BF1 secret-name references only; no credential literals")
	if veto, seen := bf1HasVetoSeverity(t, scoped); veto {
		t.Errorf("secret-name literals vetoed the scoped review: severities=%v findings=%v", seen, e2eutil.FindingRows(t, scoped))
	}
	if status := e2eutil.StringField(t, scoped, "status"); status != "approved" {
		t.Errorf("secret-name scoped review status=%q, want approved", status)
	}
	verdict, evidence, raw := bf1ReadEvidence(t, f, release)
	if verdict != "structural_precondition_passed" {
		t.Errorf("secret-name evidence verdict=%q, want structural_precondition_passed", verdict)
	}
	if !evidence.Complete || evidence.Version != 2 || evidence.Slot != "static" || evidence.Provider.ID != "weft-local" {
		t.Errorf("secret-name evidence incomplete/foreign: %+v", evidence)
	}
	// Default release policy and static adapter with secret policy revision 2.
	if evidence.Policy != "d050e4116f8ad32076a92f0f5dc8e76f2fcbd50fc601ee0fee1d7f9c2f4befe9" ||
		evidence.Adapter.Config != "7e311dea9fc9d331d7c65e2b54b5a643c8197c33111232709ae3c5de00478d97" {
		t.Errorf("unexpected secret-name policy: %+v", evidence)
	}
	t.Logf("arm1 secret-name evidence: verdict=%s raw=%s", verdict, raw)

	// Positive control: a credential-looking literal still vetoes.
	bf1CommitFile(t, f, "cred.tf", bf1CredentialContent)
	credential := bf1Exec(t, f, "code", "review", "--project-id", p, "--release-id", release, "--code-files", `["cred.tf"]`, "--root", f.Root, "--guidance", "BF1 credential literal must veto")
	object := e2eutil.DecodeObject(t, credential.Out)
	if status := e2eutil.StringField(t, object, "status"); status != "needs_revision" {
		t.Errorf("credential literal scoped review status=%q, want needs_revision", status)
	}
	if veto, seen := bf1HasVetoSeverity(t, object); !veto {
		t.Errorf("credential literal did not produce a HIGH/CRITICAL finding: severities=%v", seen)
	}
	t.Logf("arm1 credential control exit=%d status=%s", credential.Code, e2eutil.StringField(t, object, "status"))
}

// bf1UnscopedVeto drives an unscoped review with a CRITICAL finding (fix
// e71010518): the plugin DTO carried by CLI and MCP must state
// scoped_would_veto=true plus the summary sentence, without dropping existing
// fields or changing the CLI exit code (0).
func bf1UnscopedVeto(t *testing.T, binary string) {
	f := e2eutil.NewCLIFixture(t, binary)
	bf1CommitGit(t, f, map[string]string{"cred.tf": bf1CredentialContent})

	cli := bf1Exec(t, f, "code", "review", "--code-files", `["cred.tf"]`, "--root", f.Root, "--guidance", "BF1 unscoped veto disclosure")
	if cli.Code != 0 {
		t.Fatalf("unscoped review exit=%d, want 0 (unchanged)\nstdout=%s\nstderr=%s", cli.Code, cli.Out, cli.Err)
	}
	cliObject := e2eutil.DecodeObject(t, cli.Out)
	bf1AssertVetoFields(t, cliObject, "CLI")
	bf1AssertExistingReviewFields(t, cliObject, "CLI")

	mcp := e2eutil.StartMCPWithBinary(t, binary, f.DB, f.Root, f.Env...)
	raw := mcp.CallTool("code", map[string]any{"action": "review", "code_files": `["cred.tf"]`, "root": f.Root, "guidance": "BF1 unscoped veto disclosure"})
	mcpObject := e2eutil.ToolObject(t, raw)
	bf1AssertVetoFields(t, mcpObject, "MCP")
	bf1AssertExistingReviewFields(t, mcpObject, "MCP")
	if err := mcp.CloseAndReap(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if !t.Failed() {
		t.Log("arm2: CLI and MCP both carried scoped_would_veto=true with the summary sentence and unchanged existing fields")
	}
}

// bf1AssertVetoFields pins the two new unscoped fields on one surface.
func bf1AssertVetoFields(t *testing.T, m map[string]any, surface string) {
	t.Helper()
	veto, ok := m["scoped_would_veto"].(bool)
	if !ok {
		t.Errorf("%s: scoped_would_veto missing or not a bool (got %T)", surface, m["scoped_would_veto"])
	} else if !veto {
		t.Errorf("%s: scoped_would_veto=false, want true for a CRITICAL finding", surface)
	}
	summary, ok := m["scoped_would_veto_summary"].(string)
	if !ok || strings.TrimSpace(summary) == "" {
		t.Errorf("%s: scoped_would_veto_summary=%v, want a non-empty sentence", surface, m["scoped_would_veto_summary"])
	}
	// The true field is only meaningful if the CRITICAL trigger is present.
	if has, seen := bf1HasVetoSeverity(t, m); !has {
		t.Errorf("%s: no HIGH/CRITICAL finding behind scoped_would_veto; severities=%v", surface, seen)
	}
}

// bf1AssertExistingReviewFields pins the pre-existing unscoped DTO fields whose
// presence and shape must not change with the fix.
func bf1AssertExistingReviewFields(t *testing.T, m map[string]any, surface string) {
	t.Helper()
	for _, key := range []string{"status", "disposition", "plugin_source", "provider", "mode", "trust", "review_kind"} {
		if _, ok := m[key]; !ok {
			t.Errorf("%s: existing field %q missing", surface, key)
		}
	}
	// Local code review is a scoreless structural result: it names the rule
	// checks it ran and claims no content evaluation.
	if v, ok := m["score"]; ok {
		t.Errorf("%s: structural review carries score=%v, want no score", surface, v)
	}
	if m["review_scope"] != "structural" || m["content_evaluated"] != false {
		t.Errorf("%s: review_scope=%v content_evaluated=%v, want structural/false", surface, m["review_scope"], m["content_evaluated"])
	}
	if checks, ok := m["checks_run"].([]any); !ok || len(checks) == 0 {
		t.Errorf("%s: checks_run=%v (type %T), want a non-empty array", surface, m["checks_run"], m["checks_run"])
	}
	if _, ok := m["findings"].([]any); !ok {
		t.Errorf("%s: findings=%v (type %T), want array", surface, m["findings"], m["findings"])
	}
}
