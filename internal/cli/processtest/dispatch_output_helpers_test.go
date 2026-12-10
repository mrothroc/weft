package processtest

import "strings"

func cliTerminalCount(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "outcome=") {
			count++
		}
	}
	return count
}
