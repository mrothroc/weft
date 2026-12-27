package cli

import "wefthq.dev/weft/internal/testutil/clifixture"

func cliTerminalCount(text string) int { return clifixture.TerminalCount(text) }
