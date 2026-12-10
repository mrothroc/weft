package lintvocab

import "testing"

// TestBackendTermsFireOnOffenders proves every shared backend token is
// wired with a regex that actually matches a representative offender. A
// token added to backendTerms without a working regex is caught here.
func TestBackendTermsFireOnOffenders(t *testing.T) {
	offenders := map[string]string{
		"C2":           "// completed in C2",
		"c2client":     "// uses c2client to reach the fleet",
		"Cloud Run":    "// deployed to Cloud Run",
		"GCS":          "// artifacts land in GCS",
		"Firestore":    "// persisted to Firestore",
		"Firebase":     "// verified as a Firebase ID token",
		"BigQuery":     "// analytics via BigQuery",
		"gcloud":       "// run gcloud to deploy",
		"GCP":          "// hosted on GCP",
		"Google Cloud": "// backed by Google Cloud",
	}
	terms := BackendTerms()
	if len(offenders) != len(terms) {
		t.Fatalf("offender map has %d entries but BackendTerms has %d — keep them in lockstep", len(offenders), len(terms))
	}
	for _, tm := range terms {
		line, ok := offenders[tm.Name]
		if !ok {
			t.Fatalf("no offender fixture for token %q", tm.Name)
		}
		if !tm.Re.MatchString(line) {
			t.Fatalf("token %q did not fire on offender %q", tm.Name, line)
		}
	}
}

// TestBackendTermsDoNotFireOnNearMisses locks in the precision the guards
// depend on: lowercase code-symbol references and known false positives must
// NOT match, so accurate `worker:c2` / `pkg/c2` references survive in a
// neutralized doc.
func TestBackendTermsDoNotFireOnNearMisses(t *testing.T) {
	nearMisses := []string{
		"the worker:c2 capability lives in internal/cli",
		"pkg/c2/gen was deleted in R6",
		"command-and-control callbacks are a security concern",
		"0xC2 is a byte value",
		"MAX_C2 is an underscore constant",
		"GCStats is GC statistics",
		"https://storage.googleapis.com/bucket/ws.tar.gz",
	}
	for _, term := range BackendTerms() {
		for _, line := range nearMisses {
			if term.Re.MatchString(line) {
				t.Errorf("token %q wrongly fired on near-miss %q", term.Name, line)
			}
		}
	}
}
