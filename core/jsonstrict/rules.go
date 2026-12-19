package jsonstrict

// emittedRules is every rule this package reports from refusal. A caller that
// relays a rule across an untrusted boundary consults KnownRule so arbitrary
// backend text cannot masquerade as decoder metadata.
var emittedRules = map[string]struct{}{
	"size":                  {},
	"invalid_utf8":          {},
	"single_value":          {},
	"max_depth":             {},
	"syntax":                {},
	"exact_duplicate":       {},
	"fold_duplicate":        {},
	"destination":           {},
	"conversion":            {},
	"custom_representation": {},
	"unknown_field":         {},
	"field_case":            {},
	"map_key_type":          {},
	"object":                {},
}

// KnownRule reports whether rule is one this package emits from refusal.
func KnownRule(rule string) bool {
	_, ok := emittedRules[rule]
	return ok
}

// ValidPath reports whether path has the value-free shape this package renders:
// the root "$" followed by object segments (a dot and a nonempty key) or
// zero-based array indexes ("[n]"). Keys are limited to ASCII letters, digits,
// underscores and hyphens so an untrusted caller cannot relay arbitrary text
// through a path.
func ValidPath(path string) bool {
	if len(path) == 0 || path[0] != '$' {
		return false
	}
	for rest := path[1:]; rest != ""; {
		switch rest[0] {
		case '.':
			rest = rest[1:]
			n := 0
			for n < len(rest) && pathKeyByte(rest[n]) {
				n++
			}
			if n == 0 {
				return false
			}
			rest = rest[n:]
		case '[':
			rest = rest[1:]
			n := 0
			for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
				n++
			}
			if n == 0 || n == len(rest) || rest[n] != ']' {
				return false
			}
			rest = rest[n+1:]
		default:
			return false
		}
	}
	return true
}

func pathKeyByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}
