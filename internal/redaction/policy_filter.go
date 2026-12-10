package redaction

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
)

// A filter can only reject a regex invocation, never supply its match or masks.
// Derive necessary literals from the authoritative regex so future rule changes
// cannot silently leave a separately maintained prefix list behind.
type policyLiteral struct {
	text string
	fold bool
}
type policyRule struct {
	pattern  *regexp.Regexp
	group    int
	literals []policyLiteral
}

func newPolicyRule(pattern *regexp.Regexp, group int) policyRule {
	parsed, err := syntax.Parse(pattern.String(), syntax.Perl)
	var literals []policyLiteral
	if err == nil {
		literals = necessaryPolicyLiterals(parsed)
	}
	return policyRule{pattern: pattern, group: group, literals: literals}
}
func necessaryPolicyLiterals(node *syntax.Regexp) []policyLiteral {
	literals, _ := policyLiteralPrefixes(node)
	return literals
}

// complete means every consumed byte in this subexpression belongs to one of
// these literal strings. Concatenation then extends factored prefixes: the
// parser's A(PI|CCESS) is API or ACCESS, not a one-letter candidate on every
// stack line. Unsupported expressions stop extension, never narrow a filter.
func policyLiteralPrefixes(node *syntax.Regexp) ([]policyLiteral, bool) {
	switch node.Op {
	case syntax.OpCapture:
		return policyLiteralPrefixes(node.Sub[0])
	case syntax.OpConcat:
		prefixes := []policyLiteral{{}}
		for _, sub := range node.Sub {
			switch sub.Op {
			case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
				continue
			}
			parts, complete := policyLiteralPrefixes(sub)
			if len(parts) == 0 || len(prefixes)*len(parts) > 64 {
				if prefixes[0].text == "" {
					return nil, false
				}
				return prefixes, false
			}
			var next []policyLiteral
			for _, prefix := range prefixes {
				for _, part := range parts {
					fold := prefix.fold || part.fold
					text := prefix.text + part.text
					if fold {
						text = foldPolicyText(text)
					}
					next = append(next, policyLiteral{text: text, fold: fold})
				}
			}
			prefixes = next
			if !complete {
				return prefixes, false
			}
		}
		if prefixes[0].text != "" {
			return prefixes, true
		}
	case syntax.OpAlternate:
		var all []policyLiteral
		complete := true
		for _, sub := range node.Sub {
			part, whole := policyLiteralPrefixes(sub)
			if len(part) == 0 || len(all)+len(part) > 64 {
				return nil, false
			}
			all = append(all, part...)
			complete = complete && whole
		}
		return all, complete
	case syntax.OpLiteral:
		if len(node.Rune) == 0 {
			return nil, false
		}
		// Regex input decodes UTF-8; literal RuneError can match invalid bytes.
		// Keep all non-ASCII literal rules on the authoritative regex path.
		for _, r := range node.Rune {
			if r > unicode.MaxASCII {
				return nil, false
			}
		}
		fold := node.Flags&syntax.FoldCase != 0
		literal := string(node.Rune)
		if fold {
			literal = foldPolicyText(literal)
		}
		return []policyLiteral{{text: literal, fold: fold}}, true
	}
	return nil, false
}

// Go regex case folding uses unicode.SimpleFold. Derive its non-ASCII aliases
// for ASCII letters from the same runtime tables, including long s and Kelvin
// sign. Lowercasing alone would miss e.g. paſsword and weaken the policy.
var policyFoldAliases = func() [][2]string {
	var aliases [][2]string
	for ascii := 'a'; ascii <= 'z'; ascii++ {
		for r := unicode.SimpleFold(ascii); r != ascii; r = unicode.SimpleFold(r) {
			if r > unicode.MaxASCII {
				aliases = append(aliases, [2]string{string(r), string(ascii)})
			}
		}
	}
	return aliases
}()

type policyLineFold struct {
	text  string
	ready bool
}

func foldPolicyText(line string) string {
	folded := strings.ToLower(line)
	for _, alias := range policyFoldAliases {
		if strings.Contains(folded, alias[0]) {
			folded = strings.ReplaceAll(folded, alias[0], alias[1])
		}
	}
	return folded
}
func (f *policyLineFold) get(line string) string {
	if !f.ready {
		f.text = foldPolicyText(line)
		f.ready = true
	}
	return f.text
}
func (r policyRule) possible(line string, folded *policyLineFold) bool {
	if len(r.literals) == 0 {
		return true
	}
	for _, literal := range r.literals {
		haystack := line
		if literal.fold {
			haystack = folded.get(line)
		}
		if strings.Contains(haystack, literal.text) {
			return true
		}
	}
	return false
}

var contextPolicyRules = []policyRule{newPolicyRule(authHeaderPattern, 3), newPolicyRule(bearerPattern, 2), newPolicyRule(assignmentPattern, 2)}

// Keep the original registry stable; structural fields use the same matching
// mechanism in an additive registry, including its conservative fallback.
var structuralPolicyRules = []policyRule{
	newPolicyRule(urlIdentityPattern, 2), newPolicyRule(sshIdentityPattern, 2),
	newPolicyRule(sshDenialIdentityPattern, 2), newPolicyRule(authenticationIdentityPattern, 2),
	newPolicyRule(sensitiveOperandPattern, 2), newPolicyRule(shortAssignmentPattern, 2),
}
var tokenPolicyRules = func() []policyRule {
	rules := make([]policyRule, 0, len(tokenPatterns))
	for _, pattern := range tokenPatterns {
		rules = append(rules, newPolicyRule(pattern, 0))
	}
	return rules
}()
