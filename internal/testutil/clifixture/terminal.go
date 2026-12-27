package clifixture

import "strings"

func TerminalCount(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "outcome=") {
			count++
		}
	}
	return count
}
