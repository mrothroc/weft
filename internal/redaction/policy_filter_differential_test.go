package redaction

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The regexes remain the oracle. Fixture keys deliberately use the full rule:
// adding or changing a configured pattern requires a reviewed positive shape.
func policyFilterCredentialShapes() map[string][]string {
	return map[string][]string{
		urlIdentityPattern.String():                         {"https://alice:opaque@proxy.invalid/repo", "SSH://login@host/repo"},
		sshIdentityPattern.String():                         {"opaque@host:repo", "opaque@host's password:", "'Decoded Login'@host: Permission denied"},
		sshDenialIdentityPattern.String():                   {"Decoded Login@host: Permission denied (publickey).", `ssh: Decoded\ Login@host: Permission denied`},
		authenticationIdentityPattern.String():              {"Authentication failed for 'transformed-login'", "Authenticating to host:22 as 'transformed-login'"},
		sensitiveOperandPattern.String():                    {"--password=x", "--proxy-user alice:p", "-c private.setting=opaque-value", "-u x"},
		shortAssignmentPattern.String():                     {"password=x", "token=q", "secret: 'v'"},
		authHeaderPattern.String():                          {"Authorization: Bearer opaque.private-value", "AUTHORIZATION = Token x-private", "authorization: Basic dXNlcjpwYXNz", "authorization: opaque-private", "authorization:Bearer", "Authorization\t:\tBearer\topaque-value"},
		bearerPattern.String():                              {"Bearer opaque.private-value", "BEARER aB09._~+/=-", "bearer\topaque-value"},
		assignmentPattern.String():                          assignmentCredentialShapes(),
		`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`: {"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJmaXh0dXJlIn0.c2lnbmF0dXJl", "eyJa_b-0.pAyLoAd_9.sig-0"},
		`\bsk-[A-Za-z0-9]{16,}`:                             {"sk-aB0123456789cDef", "sk-" + strings.Repeat("x", 64)},
		`\bgithub_pat_[A-Za-z0-9_]{20,}`:                    {"github_pat_aB0123456789cDeF_1234", "github_pat_" + strings.Repeat("_", 20)},
		`\bghp_[A-Za-z0-9]{20,}`:                            {"ghp_aB0123456789cDeF1234", "ghp_" + strings.Repeat("A", 40)},
		`\bgho_[A-Za-z0-9]{20,}`:                            {"gho_aB0123456789cDeF1234", "gho_" + strings.Repeat("0", 20)},
		`\bxox[baprs]-[A-Za-z0-9-]{10,}`:                    {"xoxb-1234567890", "xoxa-aB01234567", "xoxp-12345-67890", "xoxr-1234567890", "xoxs-1234567890"},
		`\bAKIA[0-9A-Z]{16}\b`:                              {"AKIA0123456789ABCDEF", "AKIAABCDEFGHIJKLMNOP"},
		`\bglpat-[A-Za-z0-9_-]{16,}`:                        {"glpat-aB0123456789cDeF", "glpat_ignored glpat-0123456789_-abcd"},
		`\bAIza[0-9A-Za-z_-]{20,}`:                          {"AIza0123456789aBcD_-1234", "AIza" + strings.Repeat("x", 39)},
	}
}
func assignmentCredentialShapes() []string {
	var shapes []string
	for _, key := range []string{"access_token", "access-token", "accesstoken", "refresh_token", "refresh-token", "refreshtoken", "token", "secret", "password", "passwd", "api_key", "api-key", "apikey", "access_key", "access-key", "accesskey", "credential"} {
		for _, form := range []string{"%s=opaque-private-value", "%s : opaque-private-value", `"%s":"opaque-private-value"`, `'%s' = 'opaque-private-value'`, "%s\t=\topaque-private-value"} {
			shapes = append(shapes, fmt.Sprintf(form, key))
		}
	}
	return shapes
}
func allPolicyFilterRules() []policyRule {
	rules := append(append([]policyRule(nil), contextPolicyRules...), tokenPolicyRules...)
	return append(rules, structuralPolicyRules...)
}

// Enumerate aliases from the regex engine's Unicode tables instead of assuming
// lower/upper casing is sufficient. For ASCII letters this includes Kelvin and
// long s; loops also cover every other SimpleFold alias in the supplied shapes.
func policyFilterCorpus() []string {
	seen := map[string]bool{}
	var corpus []string
	add := func(value string) {
		if !seen[value] {
			seen[value] = true
			corpus = append(corpus, value)
		}
	}
	for _, rule := range allPolicyFilterRules() {
		for _, shape := range policyFilterCredentialShapes()[rule.pattern.String()] {
			variants := []string{shape, strings.ToUpper(shape), strings.ToLower(shape)}
			alternating := []rune(shape)
			for n, r := range alternating {
				if n%2 == 0 {
					alternating[n] = unicode.ToUpper(r)
				} else {
					alternating[n] = unicode.ToLower(r)
				}
			}
			variants = append(variants, string(alternating))
			for at, r := range shape {
				for alias := unicode.SimpleFold(r); alias != r; alias = unicode.SimpleFold(alias) {
					variants = append(variants, shape[:at]+string(alias)+shape[at+len(string(r)):])
				}
			}
			for _, value := range variants {
				for _, line := range []string{value, "prefix: " + value + " suffix", "(" + value + ")", value + " ; " + value, "\xff " + value + "\x00", "x" + value, value + "x", "_" + value + "_", "\n" + value + "\r\n"} {
					add(line)
				}
			}
			// Near misses cover the same boundaries, lengths and punctuation as positives.
			add(shape[:len(shape)-1])
			add(strings.ReplaceAll(shape, "_", "!"))
			add(strings.ReplaceAll(shape, "-", "!"))
			add(strings.ReplaceAll(shape, ":", "!"))
		}
	}
	for _, line := range []string{"", "ordinary stack frame runtime.go:231 +0x42", "Bearer", "bearerx opaque-private", "xBearer opaque-private", "xpassword=opaque-private-value", "password=short", "tokenized=opaque-private-value", "sk-0123456789abcde", "ghp_0123456789012345678", "AKIA0123456789ABCDEFx", "authorization: Kelvin", "api_Key=opaque-private-value", "paſſword=opaque-private-value", "ſecret=opaque-private-value", "ſK-token ordinary", "\xff\xfe\x00"} {
		add(line)
	}
	return corpus
}
func assertPolicyFilterDifferential(t testing.TB, line string) {
	t.Helper()
	// Share the fold cache exactly as the production planner does across BOTH lists.
	var folded policyLineFold
	for _, rule := range allPolicyFilterRules() {
		possible := rule.possible(line, &folded)
		if rule.pattern.MatchString(line) && !possible {
			t.Fatalf("prefilter false negative: regex=%q literals=%+v input=%q", rule.pattern.String(), rule.literals, line)
		}
	}
}
func TestPolicyFilterDifferentialCredentialCorpus(t *testing.T) {
	shapes := policyFilterCredentialShapes()
	for _, rule := range allPolicyFilterRules() {
		fixtures, ok := shapes[rule.pattern.String()]
		if !ok || len(fixtures) == 0 {
			t.Fatalf("configured regex lacks credential corpus: %q", rule.pattern)
		}
		for _, fixture := range fixtures {
			if !rule.pattern.MatchString(fixture) {
				t.Fatalf("credential fixture is not a positive regex match: regex=%q fixture=%q", rule.pattern, fixture)
			}
		}
	}
	corpus := policyFilterCorpus()
	for _, line := range corpus {
		assertPolicyFilterDifferential(t, line)
	}
	t.Logf("differential corpus: %d inputs x %d configured regexes", len(corpus), len(allPolicyFilterRules()))
}
func FuzzPolicyFilterDifferential(f *testing.F) {
	for _, line := range policyFilterCorpus() {
		f.Add(line)
	}
	f.Fuzz(func(t *testing.T, line string) { assertPolicyFilterDifferential(t, line) })
}
func TestPolicyFilterIrreducibleAlwaysUsesRegex(t *testing.T) {
	for _, pattern := range []string{`[a-z]token`, `a*token`, `a+token`, `(?:token)?secret`, `(?:authorization|)token`, `(?i)éclair`, `\x{FFFD}token`} {
		rule := newPolicyRule(regexp.MustCompile(pattern), 0)
		if len(rule.literals) != 0 {
			t.Fatalf("irreducible regex unexpectedly filtered: regex=%q literals=%+v", pattern, rule.literals)
		}
		for _, input := range []string{"atoken", "", "ordinary", "z_token", "aaatoken", "secret", "token", "éclair", "\xfftoken"} {
			var folded policyLineFold
			if !rule.possible(input, &folded) {
				t.Fatalf("irreducible rule skipped full regex path: regex=%q input=%q full_match=%t", pattern, input, rule.pattern.MatchString(input))
			}
		}
	}
}
