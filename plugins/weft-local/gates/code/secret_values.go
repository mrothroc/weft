package code

import (
	"math"
	"strings"
)

// secretLiteralSeverity implements policy 2 in one line-local pass. Substrings
// refer to the original line; ordinary non-matching lines allocate nothing.
// It is a lexical heuristic, not a language parser or credential validator.
func secretLiteralSeverity(line string) string {
	severity := ""
	for i := 0; i < len(line); {
		start := i
		cli := line[i] == '-' && i+1 < len(line) && line[i+1] == '-' && (i == 0 || secretSpace(line[i-1]))
		if cli {
			i += 2
			start = i
		}
		var key string
		if i < len(line) && (line[i] == '\'' || line[i] == '"') {
			end := secretQuoteEnd(line, i)
			if end < 0 {
				break
			}
			key = line[i+1 : end]
			i = end + 1
		} else {
			if i >= len(line) || !secretIdentifierStart(line[i]) {
				i++
				continue
			}
			for i < len(line) && secretIdentifierByte(line[i]) {
				i++
			}
			key = line[start:i]
		}
		kind := secretKeyKind(key)
		if kind == 0 {
			continue
		}
		j := secretSkipSpace(line, i)
		if j >= len(line) || (line[j] != '=' && (cli || line[j] != ':')) {
			continue
		}
		if line[j] == ':' && j+1 < len(line) && line[j+1] == '=' {
			j++
		}
		j = secretSkipSpace(line, j+1)
		if j >= len(line) {
			continue
		}
		var value string
		if line[j] == '\'' || line[j] == '"' {
			end := secretQuoteEnd(line, j)
			if end < 0 {
				break
			}
			value = line[j+1 : end]
			i = end + 1
		} else if cli || kind == 2 {
			end := j
			for end < len(line) && !secretSpace(line[end]) && !strings.ContainsRune(",;)}]'\"", rune(line[end])) {
				end++
			}
			value = line[j:end]
			i = end
			if strings.ContainsAny(value, "([") {
				continue
			}
			// Bare API identifiers are expressions, not literal evidence.
			if !cli && !strings.ContainsAny(value, "0123456789/+=.-$") {
				continue
			}
		} else {
			continue
		}
		candidate := secretValueSeverity(value, secretLiteralMinimum(kind))
		if candidate == "CRITICAL" {
			return candidate
		}
		if candidate != "" {
			severity = candidate
		}
	}
	return severity
}

// secretLiteralMinimum is the shortest literal that can qualify for a key kind.
// Password contexts treat an 8-byte literal as credential material; generic
// secret/token and API-key contexts keep the 12-byte floor.
func secretLiteralMinimum(kind int) int {
	if kind == 3 {
		return 8
	}
	return 12
}

// secretKeyKind returns 1 for generic secret contexts, 2 for API-key contexts
// and 3 for password contexts. Components split on '_'/'-' and on lower-to-upper
// case boundaries, so camelCase credential names such as authToken, clientSecret
// and dbPassword are recognized. Matching stays component-whole, so an
// incidental suffix such as "tokenized" does not match.
func secretKeyKind(key string) int {
	if len(key) == 0 || !secretIdentifierStart(key[0]) {
		return 0
	}
	for i := 0; i < len(key); i++ {
		if !secretIdentifierByte(key[i]) {
			return 0
		}
	}
	kind := 0
	api := false
	start := 0
	for i := 1; i <= len(key); i++ {
		boundary := i == len(key)
		skip := 0
		if i < len(key) {
			switch {
			case key[i] == '_' || key[i] == '-':
				boundary, skip = true, 1
			case key[i-1] >= 'a' && key[i-1] <= 'z' && key[i] >= 'A' && key[i] <= 'Z':
				boundary = true
			}
		}
		if !boundary {
			continue
		}
		if part := key[start:i]; part != "" {
			switch {
			case strings.EqualFold(part, "apikey") || (api && strings.EqualFold(part, "key")):
				kind = 2
			case kind == 0 && (strings.EqualFold(part, "secret") || strings.EqualFold(part, "token")):
				kind = 1
			case strings.EqualFold(part, "password") || strings.EqualFold(part, "passwd") || strings.EqualFold(part, "pwd"):
				if kind != 2 {
					kind = 3
				}
			}
			api = strings.EqualFold(part, "api")
		}
		start = i + skip
	}
	return kind
}

func secretIdentifierStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
func secretIdentifierByte(b byte) bool {
	return secretIdentifierStart(b) || b >= '0' && b <= '9' || b == '-'
}

// secretEnvByte reports whether b is allowed in an environment-shaped name
// ([A-Z_][A-Z0-9_]*).
func secretEnvByte(b byte) bool {
	return b == '_' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
func secretSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\r' || b == '\n' }
func secretSkipSpace(s string, i int) int {
	for i < len(s) && secretSpace(s[i]) {
		i++
	}
	return i
}
func secretQuoteEnd(s string, start int) int {
	for i := start + 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == s[start] {
			return i
		}
	}
	return -1
}

// Runtime substitutions are never expanded. Test literal spans separately so a
// reference cannot hide an independently qualifying embedded literal, then test
// the spans joined together so a reference cannot split one qualifying literal
// below the length floor.
func secretValueSeverity(value string, minLen int) string {
	start, references := 0, false
	var joined strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] == '\\' {
			i++
			continue
		}
		end := secretReferenceEnd(value, i)
		if end == i {
			continue
		}
		if credentialLikeAtLeast(value[start:i], minLen) {
			return "CRITICAL"
		}
		references = true
		joined.WriteString(value[start:i])
		start = end
		i = end - 1
	}
	if credentialLikeAtLeast(value[start:], minLen) {
		return "CRITICAL"
	}
	if references {
		joined.WriteString(value[start:])
		if credentialLikeAtLeast(joined.String(), minLen) {
			return "CRITICAL"
		}
		return ""
	}
	return "INFO"
}

func secretReferenceEnd(s string, i int) int {
	start := i
	if s[i] == '`' {
		if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
			return i + end + 2
		}
		return len(s)
	}
	if s[i] != '$' {
		return i
	}
	i++
	doubleDollar := false
	if i < len(s) && s[i] == '$' {
		i++
		doubleDollar = true
	}
	if i >= len(s) {
		return start
	}
	if s[i] == '{' || s[i] == '(' {
		open, close := s[i], byte('}')
		if open == '(' {
			close = ')'
		}
		depth := 1
		for i++; i < len(s); i++ {
			if s[i] == open {
				depth++
			}
			if s[i] == close {
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
		return len(s)
	}
	if !secretIdentifierStart(s[i]) {
		return start
	}
	end := i
	for end < len(s) && (secretIdentifierStart(s[end]) || s[end] >= '0' && s[end] <= '9') {
		end++
	}
	if doubleDollar {
		return end
	}
	// Strict environment shape: a bare $word is a runtime reference only when
	// the whole word matches [A-Z_][A-Z0-9_]*. Every other word -- lowercase,
	// mixed-case, or with a digit below the initial uppercase/underscore -- is
	// literal text, so a credential cannot hide behind a bare $identifier.
	for j := i; j < end; j++ {
		if secretEnvByte(s[j]) {
			continue
		}
		return start
	}
	return end
}

func credentialLike(value string) bool {
	return credentialLikeAtLeast(value, 12)
}

func credentialLikeAtLeast(value string, minLen int) bool {
	if len(value) < minLen {
		return false
	}
	var classes uint8
	for i := 0; i < len(value); i++ {
		b := value[i]
		switch {
		case b < ' ' || b > '~':
			return false
		case b >= 'a' && b <= 'z':
			classes |= 1
		case b >= 'A' && b <= 'Z':
			classes |= 2
		case b >= '0' && b <= '9':
			classes |= 4
		case !strings.ContainsRune("-_./: ", rune(b)):
			classes |= 8
		}
	}
	return classes != 0 && classes&(classes-1) != 0 && secretEntropy(value) >= 3.0
}

// secretEntropy measures byte-wise Shannon entropy in bits per byte, using
// logarithm base 2. Empty input has entropy zero. Zero-frequency buckets are
// skipped, avoiding log2(0), division by zero, and NaN for empty/repeated input.
func secretEntropy(value string) float64 {
	if len(value) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(value); i++ {
		counts[value[i]]++
	}
	var entropy float64
	for _, count := range counts {
		if count == 0 {
			continue
		}
		p := float64(count) / float64(len(value))
		entropy -= p * math.Log2(p)
	}
	return entropy
}
