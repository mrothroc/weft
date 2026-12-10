package plugin

import (
	"strings"
	"unicode"
)

// ListOutputFormatFlag is reserved for the host's proxied list commands.
const ListOutputFormatFlag = "output-format"

// ToolCLIFlagName converts a tool schema property or alias to its CLI flag name.
func ToolCLIFlagName(s string) string {
	var b strings.Builder
	lastDash := false
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case r == '_' || unicode.IsSpace(r) || r == '-':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		case unicode.IsUpper(r):
			if b.Len() > 0 && !lastDash && startsUpperWord(runes, i) {
				b.WriteByte('-')
			}
			b.WriteRune(unicode.ToLower(r))
			lastDash = false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(r))
			lastDash = false
		default:
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func startsUpperWord(runes []rune, i int) bool {
	if i == 0 {
		return false
	}
	prev := runes[i-1]
	if unicode.IsLower(prev) || unicode.IsDigit(prev) {
		return true
	}
	nextExists := i+1 < len(runes)
	return unicode.IsUpper(prev) && nextExists && unicode.IsLower(runes[i+1])
}
