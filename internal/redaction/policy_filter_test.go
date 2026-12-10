package redaction

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
)

func TestPolicyFiltersPreserveRegexMatches(t *testing.T) {
	samples := []string{
		"Authorization: Bearer opaque-private-value",
		"Bearer opaque-private-value",
		"refresh_token=opaque-private-value",
		"eyJheader.payload.signature",
		"sk-0123456789abcdef",
		"github_pat_01234567890123456789",
		"ghp_01234567890123456789",
		"gho_01234567890123456789",
		"xoxb-0123456789",
		"AKIA0123456789ABCDEF",
		"glpat-0123456789abcdef",
		"AIza01234567890123456789012345678901",
	}
	rules := append(append([]policyRule(nil), contextPolicyRules...), tokenPolicyRules...)
	if len(rules) != len(samples) {
		t.Fatal("add a positive sample for every policy rule")
	}
	for i, rule := range rules {
		t.Run(rule.pattern.String(), func(t *testing.T) {
			seed := samples[i]
			if !rule.pattern.MatchString(seed) {
				t.Fatal("positive sample does not match original rule")
			}
			// Include every original assignment-key alternative, not merely one
			// representative of its factored syntax tree.
			corpus := []string{seed}
			if rule.pattern == assignmentPattern {
				for _, key := range []string{"access_token", "access-token", "accesstoken", "refresh_token", "token", "secret", "password", "passwd", "api_key", "api-key", "apikey", "access_key", "access-key", "accesskey", "credential"} {
					corpus = append(corpus, key+"=opaque-private-value")
				}
			}
			for _, base := range corpus {
				variants := []string{base, strings.ToUpper(base), strings.ToLower(base)}
				for at, r := range base {
					for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
						variants = append(variants, base[:at]+string(next)+base[at+len(string(r)):])
					}
				}
				for _, variant := range variants {
					for _, context := range []string{variant, "prefix: " + variant + " suffix", "\xff " + variant + "\x00"} {
						if rule.pattern.MatchString(context) {
							var folded policyLineFold
							if !rule.possible(context, &folded) {
								t.Fatalf("filter hid a regex match: %q", context)
							}
						}
					}
				}
			}
			// The real mask planner must still invoke the authoritative matching rule.
			stream := NewStreamWithOptions(New(), StreamOptions{Patterns: true})
			output := strings.Join(append(stream.Push(seed+"\n"), stream.Finish()...), "")
			if !strings.Contains(output, Marker) {
				t.Fatalf("candidate bypassed actual policy masks: %q", output)
			}
		})
	}
}

func TestPolicyFiltersRejectOrdinaryDumpLine(t *testing.T) {
	line := "wefthq.dev/weft/internal/cli.TestWorkerLogCaptureLargeChild.func1() /private/tmp/worker_log_capture_large_test.go:58 +0xc4"
	rules := append(append([]policyRule(nil), contextPolicyRules...), tokenPolicyRules...)
	var folded policyLineFold
	for _, rule := range rules {
		if rule.possible(line, &folded) {
			t.Fatalf("ordinary dump invokes unnecessary regex: %s", rule.pattern)
		}
	}
}
func TestPolicyFilterUnknownSyntaxFallsBack(t *testing.T) {
	for _, pattern := range []string{`a*token`, `(?i)éclair`, `éclair`, `\x{FFFD}token`, `(?i)(authorization|)`, `[a-z]token`} {
		rule := newPolicyRule(regexp.MustCompile(pattern), 0)
		var folded policyLineFold
		if !rule.possible("ordinary", &folded) {
			t.Fatalf("unproven syntax skips its original regex: %s", pattern)
		}
	}
}
