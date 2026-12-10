package code

import (
	"context"
	"math"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestSecretEntropy(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        float64
	}{
		{"empty", "", 0},
		{"repeated character", "aaaaaaaaaaaaaaaa", 0},
		// Eight equally frequent bytes have exactly log2(8) = 3 bits/byte.
		{"three bit boundary", "aB0!cD1?aB0!cD1?", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := secretEntropy(tc.value)
			if math.IsNaN(got) || math.IsInf(got, 0) || got != tc.want {
				t.Fatalf("entropy = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSecretValueQualification(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"aB0!cD1?aB0!cD1?", true},
		{"aB0!cD1?aB0!cD1", false}, // unequal frequencies fall below 3
		{"Abc123!def?", false},     // shorter than 12
		{"aB0!aB0!aB0!", false},    // low entropy despite four classes
		{"database-url", false},
		{"DATABASE_SECRET", false},
		{"hardcoded123", true},
		{"hunter2supersecret", true},
		{"nonascii123é", false},
	} {
		if got := credentialLike(tc.value); got != tc.want {
			t.Errorf("credentialLike(%q) = %t, want %t", tc.value, got, tc.want)
		}
	}
}

func TestSecretLiteralExtraction(t *testing.T) {
	for _, tc := range []struct{ name, line, want string }{
		{"json key", `{"api_key": "abc123def456ghi789"}`, "CRITICAL"},
		{"single quotes", `passwd: 'hardcoded123'`, "CRITICAL"},
		{"short password alias", `pwd := "hardcoded123"`, "CRITICAL"},
		{"api hyphen alias", `api-key = "abc123def456ghi789"`, "CRITICAL"},
		{"bare api token", `api_key = abc123def456ghi789`, "CRITICAL"},
		{"bare api identifier", `api_key = credentialVariable`, ""},
		{"api call", `api_key = os.environ["SECRET"]`, ""},
		{"password call", `password = getenv("PASSWORD")`, ""},
		{"bare identifier", `secret := someVar`, ""},
		{"incidental suffix", `tokenized = "abc123def456ghi789"`, ""},
		{"invalid quoted identifier", `"secret_bad key": "abc123def456ghi789"`, ""},
		{"quoted flag spelling", `"--secret": "abc123def456ghi789"`, ""},
		{"two candidates", `secret = "database-url"; token = "abc123def456ghi789"`, "CRITICAL"},
		{"escaped delimiter", `password = "abc123\"def456ghi789"`, "CRITICAL"},
		{"unterminated literal", `token = "abc123def456ghi789'`, ""},
		{"boolean", `api_key = "false"`, "INFO"},
		{"env identifier", `token = "DATABASE_SECRET"`, "INFO"},
		{"low entropy", `token = "aaaaaaaaaaaaaaaaaaaa"`, "INFO"},
		{"shell variable", `secret = "$NAME"`, ""},
		{"shell expansion", `password = "${NAME}"`, ""},
		{"terraform", `token = "${var.auth_token}"`, ""},
		{"command substitution", "token = \"`get_token`\"", ""},
		{"shell command", `token = "$(get_token)"`, ""},
		{"literal prefix with reference", `token = "abc123def456ghi789${NAME}"`, "CRITICAL"},
		{"literal suffix with reference", `token = "${NAME}abc123def456ghi789"`, "CRITICAL"},
		{"cli literal", `runner --token="abc123def456ghi789"`, "CRITICAL"},
		{"cli name", `gcloud --secret="database-url"`, "INFO"},
		// Strict environment shape: a lowercase bare $word is literal text now, so
		// "$name" is judged (5 bytes, below the 12-byte secret floor) and is INFO.
		// INFO never vetoes, so the original false-positive report stays fixed, and
		// a lowercase bare $word can no longer hide a literal.
		{"cli variable", `gcloud --secret="$name"`, "INFO"},
		{"cli fragment", `"--secret=" + os.environ[env + "_SECRET"]`, ""},

		// Camel-case keys resolve through a lower-to-upper component boundary
		// (auth|Token, client|Secret, db|Password, api|Key). The value is 18
		// distinct bytes: lower + digit classes and entropy log2(18) ~= 4.17.
		{"camel authToken", `authToken = "abc123def456ghi789"`, "CRITICAL"},
		{"camel accessToken", `accessToken = "abc123def456ghi789"`, "CRITICAL"},
		{"camel clientSecret", `clientSecret = "abc123def456ghi789"`, "CRITICAL"},
		{"camel dbPassword", `dbPassword = "abc123def456ghi789"`, "CRITICAL"},
		{"camel userPassword", `userPassword = "abc123def456ghi789"`, "CRITICAL"},
		{"camel apiKey", `apiKey = "abc123def456ghi789"`, "CRITICAL"},

		// A mixed-case bare $word is literal text, not a runtime reference, so
		// the whole value is judged: four classes and entropy ~3.64 >= 3.0.
		{"dollar mixed-case credential", `password = "$SecretPass1234"`, "CRITICAL"},

		// Strict environment shape also makes an all-lowercase bare $word literal.
		// "$hunter2abc9xyz" is 15 bytes (>= the 8-byte password floor), three
		// classes (lower, digit, '$') and entropy log2(15) ~= 3.91 >= 3.0.
		{"dollar lowercase credential", `password = "$hunter2abc9xyz"`, "CRITICAL"},

		// ${X} is an explicit reference; the remaining spans "Abc1" and
		// "23Def456" join to "Abc123Def456": 12 distinct bytes, three classes,
		// entropy log2(12) ~= 3.58. Only the joined span clears the length floor.
		{"split literal joined", `token = "Abc1${X}23Def456"`, "CRITICAL"},

		// Three chained references with four short literal spans: "Ab3" (3),
		// "xY7" (3), "Qm9" (3) and "Zk2" (3), each below the 12-byte floor.
		// Joined with references removed: "Ab3xY7Qm9Zk2", 12 bytes, three
		// classes (lower, upper, digit), 12 distinct bytes so
		// entropy = log2(12) ~= 3.585 >= 3.0; only the joined span qualifies.
		{"chained references qualify joined", "token = \"Ab3${A}xY7$(id)Qm9`date`Zk2$HOME_DIR\"", "CRITICAL"},

		// Four short literal spans: "abcdef" (6), "ghijkl" (6), "mnopqr" (6)
		// and "stuvwx" (6), each below the floor. Joined:
		// "abcdefghijklmnopqrstuvwx", 24 bytes, but only one class (lowercase),
		// so the two-class rule fails (entropy = log2(24) ~= 4.585 is
		// irrelevant). References are present, so the value is not literal
		// evidence and there is no finding.
		{"chained references do not qualify joined", "token = \"abcdef${A}ghijkl$(id)mnopqr`date`stuvwx$HOME_DIR\"", ""},

		// Password-kind keys use an 8-byte floor: "Admin2024!" is 10 bytes,
		// four classes (lower, upper, digit, '!'), entropy ~3.12 >= 3.0.
		{"short password literal", `password = "Admin2024!"`, "CRITICAL"},

		// No '$' here is a runtime reference: the leading '$2' is not an
		// identifier start and the later '$N9qo...' word is mixed-case. The
		// whole hash is judged as literal: four classes, entropy ~5.00.
		{"bcrypt password", `password = "$2y$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"`, "CRITICAL"},

		// Strict environment-shaped bare references stay runtime substitutions, and
		// "changeme" is one class (lowercase) so it is INFO, never a veto.
		{"password env reference", `password = "$DB_PASSWORD"`, ""},
		{"password shell reference", `password = "${SECRET_REF}"`, ""},
		{"password command reference", `password = "$(vault read -field=pw secret/db)"`, ""},
		{"short password info", `password = "changeme"`, "INFO"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := secretLiteralSeverity(tc.line); got != tc.want {
				t.Fatalf("severity = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSecretNonMatchingLineAllocations(t *testing.T) {
	for _, line := range []string{"ordinary code with no assignment", "tokenized = \"some text\"", "secret = os.environ[\"SECRET\"]"} {
		allocs := testing.AllocsPerRun(100, func() {
			if _, ok := checkSecurityLine(CodeFile{Path: "file.txt"}, line, 1); ok {
				t.Fatal("unexpected finding")
			}
		})
		if allocs != 0 {
			t.Errorf("nonmatching line allocated %v times: %q", allocs, line)
		}
	}
}

func TestStaticGate_Security_InfoOnlyApprovalAndNoMaterialInFindings(t *testing.T) {
	input := CodeInput{Files: []CodeFile{{Path: "saved-plan.txt", Content: strings.Repeat("secret = \"database-url\"\n", 24)}}}
	result, err := NewStaticGate().EvaluateComplete(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	score := review.Score(result.Findings, CodeDimensions)
	if len(result.Findings) != 24 || score != 75 || ScopedDisposition(result.Findings, score) != DispositionApproved {
		t.Fatalf("INFO-only review not approved: count=%d score=%v", len(result.Findings), score)
	}
	findings := checkLineFindings(CodeFile{Path: "config.txt", Content: `token = "abc123def456ghi789"`}, securityLineCheck)
	if len(findings) != 1 || findings[0].Severity != "CRITICAL" {
		t.Fatalf("positive control: %+v", findings)
	}
	if strings.Contains(findings[0].Message+findings[0].RecommendationText(), "abc123def456ghi789") {
		t.Fatal("finding leaked captured material")
	}
}
