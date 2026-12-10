package evidence

import (
	"encoding/json"
	"testing"
)

// TestPatchEvidenceReporter_InterfaceConformance covers the cloud-sandbox
// reporter contract: a PatchEvidence value must implement
// PatchEvidenceReporter and surface the patch URI, baseline SHA, worker
// credential, and a (possibly zero) files-changed count.
func TestPatchEvidenceReporter_InterfaceConformance(t *testing.T) {
	cases := []struct {
		name         string
		ev           PatchEvidence
		wantURI      string
		wantBaseline string
		wantCred     string
		wantFiles    int
		wantStatus   PatchEvidenceStatus
	}{
		{
			name: "uploaded with full evidence",
			ev: PatchEvidence{
				PatchURIValue:         "signed://bucket/objects/task-1/patch",
				BaselineSHAValue:      "abc1234",
				WorkerCredentialValue: "cred-token-xyz",
				FilesChangedValue:     7,
				StatusValue:           PatchEvidenceUploaded,
			},
			wantURI:      "signed://bucket/objects/task-1/patch",
			wantBaseline: "abc1234",
			wantCred:     "cred-token-xyz",
			wantFiles:    7,
			wantStatus:   PatchEvidenceUploaded,
		},
		{
			name: "empty patch is still a valid reporter",
			ev: PatchEvidence{
				BaselineSHAValue:      "deadbeef",
				WorkerCredentialValue: "cred-token-xyz",
				FilesChangedValue:     0,
				StatusValue:           PatchEvidenceEmpty,
			},
			wantURI:      "",
			wantBaseline: "deadbeef",
			wantCred:     "cred-token-xyz",
			wantFiles:    0,
			wantStatus:   PatchEvidenceEmpty,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r PatchEvidenceReporter = tc.ev
			if got := r.PatchURI(); got != tc.wantURI {
				t.Errorf("PatchURI = %q, want %q", got, tc.wantURI)
			}
			if got := r.BaselineSHA(); got != tc.wantBaseline {
				t.Errorf("BaselineSHA = %q, want %q", got, tc.wantBaseline)
			}
			if got := r.WorkerCredential(); got != tc.wantCred {
				t.Errorf("WorkerCredential = %q, want %q", got, tc.wantCred)
			}
			if got := r.FilesChanged(); got != tc.wantFiles {
				t.Errorf("FilesChanged = %d, want %d", got, tc.wantFiles)
			}
			if got := r.Status(); got != tc.wantStatus {
				t.Errorf("Status = %q, want %q", got, tc.wantStatus)
			}
		})
	}
}

// TestVCSMutationReporter_InterfaceConformance covers the persistent-
// project reporter contract: a VCSMutation value must implement
// VCSMutationReporter and surface branch, commit SHA, status, and files
// changed.
func TestVCSMutationReporter_InterfaceConformance(t *testing.T) {
	cases := []struct {
		name       string
		ev         VCSMutation
		wantBranch string
		wantSHA    string
		wantStatus VCSMutationStatus
		wantFiles  int
	}{
		{
			name: "successful commit",
			ev: VCSMutation{
				BranchValue:       "feat/p5-result-contracts",
				CommitSHAValue:    "deadbeefcafef00d",
				StatusValue:       VCSMutationSuccess,
				FilesChangedValue: 12,
			},
			wantBranch: "feat/p5-result-contracts",
			wantSHA:    "deadbeefcafef00d",
			wantStatus: VCSMutationSuccess,
			wantFiles:  12,
		},
		{
			name: "no diff",
			ev: VCSMutation{
				BranchValue:    "feat/x",
				CommitSHAValue: "abc",
				StatusValue:    VCSMutationNoDiff,
			},
			wantBranch: "feat/x",
			wantSHA:    "abc",
			wantStatus: VCSMutationNoDiff,
			wantFiles:  0,
		},
		{
			name: "merge conflict",
			ev: VCSMutation{
				BranchValue:    "feat/y",
				CommitSHAValue: "",
				StatusValue:    VCSMutationMergeConflict,
			},
			wantBranch: "feat/y",
			wantSHA:    "",
			wantStatus: VCSMutationMergeConflict,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r VCSMutationReporter = tc.ev
			if got := r.Branch(); got != tc.wantBranch {
				t.Errorf("Branch = %q, want %q", got, tc.wantBranch)
			}
			if got := r.CommitSHA(); got != tc.wantSHA {
				t.Errorf("CommitSHA = %q, want %q", got, tc.wantSHA)
			}
			if got := r.Status(); got != tc.wantStatus {
				t.Errorf("Status = %q, want %q", got, tc.wantStatus)
			}
			if got := r.FilesChanged(); got != tc.wantFiles {
				t.Errorf("FilesChanged = %d, want %d", got, tc.wantFiles)
			}
		})
	}
}

// TestVCSMutationStatus_KnownValues pins down the canonical status enum.
// Persistent-project workers must report one of these so the C2 server
// can persist a stable value.
func TestVCSMutationStatus_KnownValues(t *testing.T) {
	known := map[VCSMutationStatus]bool{
		VCSMutationSuccess:       true,
		VCSMutationNoDiff:        true,
		VCSMutationMergeConflict: true,
		VCSMutationFailed:        true,
	}
	if !known[VCSMutationSuccess] || !known[VCSMutationNoDiff] || !known[VCSMutationMergeConflict] || !known[VCSMutationFailed] {
		t.Fatalf("expected canonical statuses to be defined")
	}
}

// TestPatchEvidenceJSONShape pins the wire JSON for PatchEvidence so a
// future refactor cannot silently break the contract for cloud-worker
// consumers that decode by struct.
func TestPatchEvidenceJSONShape(t *testing.T) {
	ev := PatchEvidence{
		PatchURIValue:         "signed://b/o",
		BaselineSHAValue:      "abc",
		WorkerCredentialValue: "cred",
		FilesChangedValue:     3,
		StatusValue:           PatchEvidenceUploaded,
	}
	encoded, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded PatchEvidence
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != ev {
		t.Fatalf("roundtrip mismatch: got %+v want %+v", decoded, ev)
	}
	// Spot-check key field names.
	for _, want := range []string{`"patch_uri"`, `"baseline_sha"`, `"worker_credential"`, `"files_changed"`, `"status"`} {
		if !contains(string(encoded), want) {
			t.Errorf("encoded form missing %s: %s", want, string(encoded))
		}
	}
}

// TestVCSMutationJSONShape pins the wire JSON for VCSMutation. The shape
// must remain compatible with the original wire envelope (CompletionPayload)
// fields: branch, commit_sha, status. files_changed is a later addition.
func TestVCSMutationJSONShape(t *testing.T) {
	ev := VCSMutation{
		BranchValue:       "feat/x",
		CommitSHAValue:    "abc",
		StatusValue:       VCSMutationSuccess,
		FilesChangedValue: 5,
	}
	encoded, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded VCSMutation
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != ev {
		t.Fatalf("roundtrip mismatch: got %+v want %+v", decoded, ev)
	}
	for _, want := range []string{`"branch"`, `"commit_sha"`, `"status"`, `"files_changed"`} {
		if !contains(string(encoded), want) {
			t.Errorf("encoded form missing %s: %s", want, string(encoded))
		}
	}
}

// TestPatchEvidenceStatus_CanonicalValues pins the exact string values of
// the canonical patch-evidence enum. These values ARE the wire/persisted
// contract (the C2 patch_outcome column + the OpenAPI CompleteRequest /
// TaskStatusResponse enums all use them). A silent edit here would drift
// the persisted vocabulary and break interop, so this guard fails the
// build if any value changes.
func TestPatchEvidenceStatus_CanonicalValues(t *testing.T) {
	cases := []struct {
		got  PatchEvidenceStatus
		want string
	}{
		{PatchEvidenceUploaded, "patch_uploaded"},
		{PatchEvidenceEmpty, "patch_empty"},
		{PatchEvidenceUploadFailed, "patch_upload_failed"},
		{PatchEvidenceMissingInvalid, "patch_missing_invalid"},
	}
	for _, tc := range cases {
		if string(tc.got) != tc.want {
			t.Errorf("PatchEvidenceStatus value = %q, want %q", tc.got, tc.want)
		}
	}
}

// TestNormalizePatchEvidenceStatus proves the backward-compat boundary:
// both the canonical patch_* vocabulary and the legacy bare vocabulary
// (emitted by pre-CL2 cloud-workers) normalize to the identical canonical
// status, while unknown values are rejected (not mis-promoted).
func TestNormalizePatchEvidenceStatus(t *testing.T) {
	cases := []struct {
		raw    string
		want   PatchEvidenceStatus
		wantOK bool
	}{
		// canonical (new worker)
		{"patch_uploaded", PatchEvidenceUploaded, true},
		{"patch_empty", PatchEvidenceEmpty, true},
		{"patch_upload_failed", PatchEvidenceUploadFailed, true},
		{"patch_missing_invalid", PatchEvidenceMissingInvalid, true},
		// legacy bare (old / in-flight worker)
		{"uploaded", PatchEvidenceUploaded, true},
		{"empty", PatchEvidenceEmpty, true},
		{"upload_failed", PatchEvidenceUploadFailed, true},
		// unknown
		{"", "", false},
		{"garbage", "", false},
		{"patch_uploadeds", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizePatchEvidenceStatus(tc.raw)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("NormalizePatchEvidenceStatus(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
		}
	}
}

// TestNormalizePatchEvidenceStatus_LegacyAndCanonicalAgree asserts the
// core invariant: for every outcome class, the legacy bare value and the
// canonical patch_* value normalize to the SAME canonical status. This is
// the byte-identical-persisted-value proof — the server-derived outcome
// does not depend on which worker version produced the artifact blob.
func TestNormalizePatchEvidenceStatus_LegacyAndCanonicalAgree(t *testing.T) {
	pairs := []struct{ legacy, canonical string }{
		{"uploaded", "patch_uploaded"},
		{"empty", "patch_empty"},
		{"upload_failed", "patch_upload_failed"},
	}
	for _, p := range pairs {
		legacyStatus, lok := NormalizePatchEvidenceStatus(p.legacy)
		canonStatus, cok := NormalizePatchEvidenceStatus(p.canonical)
		if !lok || !cok {
			t.Fatalf("both %q and %q must be recognized", p.legacy, p.canonical)
		}
		if legacyStatus != canonStatus {
			t.Errorf("legacy %q -> %q but canonical %q -> %q; must agree", p.legacy, legacyStatus, p.canonical, canonStatus)
		}
	}
}

// TestIsNegativePatchEvidenceStatus preserves the security trust
// boundary: negative outcomes (empty / upload_failed / missing_invalid)
// in EITHER vocabulary must be recognized as negative so the C2 server
// refuses to extract a patch URI from them. Positive / unknown values
// are not negative.
func TestIsNegativePatchEvidenceStatus(t *testing.T) {
	negatives := []string{
		"empty", "upload_failed",
		"patch_empty", "patch_upload_failed", "patch_missing_invalid",
	}
	for _, n := range negatives {
		if !IsNegativePatchEvidenceStatus(n) {
			t.Errorf("IsNegativePatchEvidenceStatus(%q) = false, want true", n)
		}
	}
	nonNegatives := []string{"uploaded", "patch_uploaded", "", "garbage"}
	for _, n := range nonNegatives {
		if IsNegativePatchEvidenceStatus(n) {
			t.Errorf("IsNegativePatchEvidenceStatus(%q) = true, want false", n)
		}
	}
}

func contains(s, substr string) bool {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
