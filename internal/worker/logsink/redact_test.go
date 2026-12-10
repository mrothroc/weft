package logsink

import (
	"os"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/redaction"
	worker "wefthq.dev/weft/internal/worker"
)

func TestWorkerLogShortSecretMatching(t *testing.T) {
	const key = "provider-canary-value-1234"
	// Worker admission refuses short credentials. Inject a matcher at the
	// rendering boundary to reproduce the corruption if such values reach it.
	redactor := NewRedactor(nil)
	redactor.matcher = redaction.New("i", "in", key)
	path := t.TempDir() + "/worker.log"
	sink, err := Open(path, Options{Redactor: redactor})
	if err != nil {
		t.Fatal(err)
	}
	const diagnostic = "time state=in_progress next=implementing class=invalid_params 401 API key expired"
	if _, err := sink.Write([]byte(diagnostic + " value=" + key + "\nnote=i other=in\n")); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := diagnostic + " value=" + redaction.Marker + "\n"; !strings.Contains(string(data), want) {
		t.Errorf("diagnostic or key redaction changed: got %q, want line %q", data, want)
	}
	if want := "note=" + redaction.Marker + " other=" + redaction.Marker + "\n"; !strings.Contains(string(data), want) {
		t.Errorf("standalone short secrets must be masked: got %q, want line %q", data, want)
	}
}

// TestRedactionOfSecretTokenInWorkerOutput is the acceptance-criteria test: a
// secret token appearing in worker output must be [REDACTED] in the on-disk file.
// It exercises the strongest guarantee (exact credential values, including a lone
// access_token pulled from the credential JSON blob) end-to-end through the Sink.
func TestRedactionOfSecretTokenInWorkerOutput(t *testing.T) {
	accessToken := "at-abcdef0123456789abcdef0123456789"
	refreshToken := "rt-zyxwvu9876543210zyxwvu9876543210"
	credBlob := `{"access_token":"` + accessToken + `","refresh_token":"` + refreshToken +
		`","worker_id":"worker-1"}`

	env := []string{
		worker.EnvCredentialVariable + "=" + credBlob,
		"WEFT_API_TOKEN=sometoken-apikey-value-1234567890",
		"UNRELATED=keepme",
	}
	red := DefaultRedactor(env)

	dir := t.TempDir()
	path := dir + "/worker-1.log"
	s, err := Open(path, Options{Redactor: red, MaxAge: 0})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Worker prints: the whole blob, the lone access token, an env api token,
	// and a raw sk-/JWT token not in our env.
	sk := "sk-livesecretkey0123456789ABCDEF"
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc123signature"
	writes := []string{
		"dumping cred: " + credBlob + "\n",
		"token=" + accessToken + " used for call\n",
		"api token is sometoken-apikey-value-1234567890 here\n",
		"provider key " + sk + " and jwt " + jwt + "\n",
		"Authorization: Bearer " + jwt + "\n",
	}
	for _, w := range writes {
		if _, err := s.Write([]byte(w)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	content := string(data)

	for _, secret := range []string{accessToken, refreshToken, sk, jwt, "sometoken-apikey-value-1234567890", credBlob} {
		if strings.Contains(content, secret) {
			t.Errorf("secret leaked into log file: %q\n--- log ---\n%s", secret, content)
		}
	}
	if !strings.Contains(content, redactionMarker) {
		t.Errorf("expected %s in log, got:\n%s", redactionMarker, content)
	}
	// Non-secret content is preserved.
	if !strings.Contains(content, "used for call") {
		t.Errorf("non-secret text was lost:\n%s", content)
	}
}

// TestRedactionAcrossWriteBoundary asserts a secret split across two Write calls
// on a single logical line is still redacted (line-buffered redaction).
func TestRedactionAcrossWriteBoundary(t *testing.T) {
	secret := "supersecretvalue-abcdef0123456789"
	red := NewRedactor([]string{secret})
	dir := t.TempDir()
	path := dir + "/w.log"
	s, err := Open(path, Options{Redactor: red, MaxAge: 0})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Split the secret across two writes, no newline until the end.
	if _, err := s.Write([]byte("prefix supersecret")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("value-abcdef0123456789 suffix\n")); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), secret) {
		t.Errorf("cross-write secret leaked: %q", data)
	}
	if !strings.Contains(string(data), redactionMarker) {
		t.Errorf("expected redaction marker, got %q", data)
	}
}

// TestRedactionOfMultiLinePEMBlock asserts a multi-line PEM private key is fully
// masked despite per-line processing.
func TestRedactionOfMultiLinePEMBlock(t *testing.T) {
	red := NewRedactor(nil)
	pem := "-----BEGIN PRIVATE KEY-----\n" +
		"MIIBVAIBADANBgkqhkiG9w0BAQEFAASCAT4wggE6AgEAAkEA\n" +
		"secretkeymaterialsecretkeymaterialsecretkeymater\n" +
		"-----END PRIVATE KEY-----\n"
	dir := t.TempDir()
	path := dir + "/w.log"
	s, err := Open(path, Options{Redactor: red, MaxAge: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("before\n" + pem + "after\n")); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	content := string(data)
	if strings.Contains(content, "secretkeymaterial") {
		t.Errorf("PEM body leaked: %q", content)
	}
	if strings.Contains(content, "MIIBVAIBADANBgkqhkiG") {
		t.Errorf("PEM body leaked: %q", content)
	}
	if !strings.Contains(content, "before") || !strings.Contains(content, "after") {
		t.Errorf("surrounding lines lost: %q", content)
	}
}

// TestRedactorSecretKeyDriftGuard asserts the log-sink secret key set stays in
// sync with the canonical worker credential env var. If someone renames
// worker.EnvCredentialVariable this fails to compile above; here we also assert
// the value is actually present in the set.
func TestRedactorSecretKeyDriftGuard(t *testing.T) {
	found := false
	for _, k := range secretEnvKeys {
		if k == worker.EnvCredentialVariable {
			found = true
		}
	}
	if !found {
		t.Fatalf("secretEnvKeys must include worker.EnvCredentialVariable (%q); got %v",
			worker.EnvCredentialVariable, secretEnvKeys)
	}
	// The historically-shared list (mirrors internal/plugin/secret_env.go).
	for _, want := range []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID"} {
		present := false
		for _, k := range secretEnvKeys {
			if k == want {
				present = true
			}
		}
		if !present {
			t.Errorf("secretEnvKeys missing %q (drift from internal/plugin/secret_env.go)", want)
		}
	}
}

// TestShortValuesRefused pins the credential floor at the sink's admission boundary.
func TestShortValuesRefused(t *testing.T) {
	r := NewRedactor([]string{"abc"})
	if r.AdmissionError() == nil {
		t.Fatal("short value silently ignored")
	}
}

func TestDefaultRedactorTaskCredentialInventory(t *testing.T) {
	const canary = "synthetic-task-credential-123"
	redactor := DefaultRedactor([]string{"WEFT_TASK_TOKEN=" + canary})
	if got := redactor.Redact("plain diagnostic " + canary); strings.Contains(got, canary) {
		t.Fatal("task credential absent from worker exact-value redaction")
	}
}

// secretInterval is a half-open [start,end) byte range in a buffer.
type secretInterval struct{ start, end int }

// mergedIntervalsForTest independently computes the union of every exact-secret
// occurrence (including overlapping occurrences) in buf, merging overlapping or
// touching ranges. It is deliberately simple so it does not mirror the
// production merging code under test.
func mergedIntervalsForTest(secrets []string, buf string) []secretInterval {
	var ivs []secretInterval
	for _, s := range secrets {
		if s == "" {
			continue
		}
		for i := 0; i+len(s) <= len(buf); i++ {
			if buf[i:i+len(s)] == s {
				ivs = append(ivs, secretInterval{i, i + len(s)})
			}
		}
	}
	sort.Slice(ivs, func(i, j int) bool {
		if ivs[i].start == ivs[j].start {
			return ivs[i].end < ivs[j].end
		}
		return ivs[i].start < ivs[j].start
	})
	var merged []secretInterval
	for _, iv := range ivs {
		if len(merged) == 0 || iv.start > merged[len(merged)-1].end {
			merged = append(merged, iv)
			continue
		}
		if iv.end > merged[len(merged)-1].end {
			merged[len(merged)-1].end = iv.end
		}
	}
	return merged
}

func strictlyInside(merged []secretInterval, pos int) bool {
	for _, iv := range merged {
		if pos > iv.start && pos < iv.end {
			return true
		}
	}
	return false
}

// TestRedactExactSecretUnion covers overlapping, nested, adjacent, repeated and
// self-overlapping exact secrets. The output must contain one redaction marker per
// merged interval and preserve every non-secret byte (AC3).
func TestRedactExactSecretUnion(t *testing.T) {
	cases := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{
			name:    "overlapping distinct secrets",
			secrets: []string{"abcdefghij", "fghijklmno"},
			in:      "abcdefghijklmno",
			want:    redactionMarker,
		},
		{
			name:    "overlapping distinct secrets with context",
			secrets: []string{"abcdefghij", "fghijklmno"},
			in:      "pre abcdefghijklmno post",
			want:    "pre " + redactionMarker + " post",
		},
		{
			name:    "secret fully inside another",
			secrets: []string{"abcdefghijklmnop", "efghijklmn"},
			in:      "zz abcdefghijklmnop qq",
			want:    "zz " + redactionMarker + " qq",
		},
		{
			name:    "adjacent secrets merge",
			secrets: []string{"aaaa1111", "bbbb2222"},
			in:      "x aaaa1111bbbb2222 y",
			want:    "x " + redactionMarker + " y",
		},
		{
			name:    "repeated secret merges",
			secrets: []string{"tok-12345678"},
			in:      "s tok-12345678tok-12345678 e",
			want:    "s " + redactionMarker + " e",
		},
		{
			name:    "overlapping same secret",
			secrets: []string{"abab-abab"},
			in:      "a abab-abab-abab b",
			want:    "a " + redactionMarker + " b",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NewRedactor(tc.secrets).Redact(tc.in)
			if got != tc.want {
				t.Fatalf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestSafeSplitNeverCutsInsideMergedSecret tries every cut for each case and
// asserts the returned offset is <= cut and never strictly inside a merged
// exact-secret interval.
func TestSafeSplitNeverCutsInsideMergedSecret(t *testing.T) {
	cases := []struct {
		name    string
		secrets []string
		buf     string
	}{
		{"overlapping distinct secrets", []string{"abcdefghij", "fghijklmno"}, "abcdefghijklmno"},
		{"overlapping distinct secrets with context", []string{"abcdefghij", "fghijklmno"}, "pre abcdefghijklmno post"},
		{"secret fully inside another", []string{"abcdefghijklmnop", "efghijklmn"}, "zz abcdefghijklmnop qq"},
		{"adjacent secrets merge", []string{"aaaa1111", "bbbb2222"}, "x aaaa1111bbbb2222 y"},
		{"repeated secret merges", []string{"tok-12345678"}, "s tok-12345678tok-12345678 e"},
		{"overlapping same secret", []string{"abab-abab"}, "a abab-abab-abab b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRedactor(tc.secrets)
			merged := mergedIntervalsForTest(tc.secrets, tc.buf)
			if len(merged) == 0 {
				t.Fatalf("test setup: no secret intervals found for %q", tc.buf)
			}
			for cut := 0; cut <= len(tc.buf); cut++ {
				got := r.SafeSplit([]byte(tc.buf), cut)
				if got < 0 || got > cut {
					t.Fatalf("cut %d: SafeSplit = %d, want in [0,%d]", cut, got, cut)
				}
				if strictlyInside(merged, got) {
					t.Fatalf("cut %d: SafeSplit = %d is strictly inside a merged secret interval %v", cut, got, merged)
				}
			}
		})
	}
}

// TestSafeSplitReportedCase pins the reported regression: cut 12 into
// "abcdefghijklmno" must back up to the merged interval's start (0), not to the
// start of the second secret (5).
func TestSafeSplitReportedCase(t *testing.T) {
	r := NewRedactor([]string{"abcdefghij", "fghijklmno"})
	if got := r.SafeSplit([]byte("abcdefghijklmno"), 12); got != 0 {
		t.Fatalf("SafeSplit cut 12 = %d, want 0 (merged interval start)", got)
	}
}
