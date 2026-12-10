package main

import (
	_ "embed"
	"strings"
)

// Both the public wrapper and its private helper read this usage contract.
// The wrapper supplies the extra registry-tool operand required by the helper.
//
//go:embed usage.txt
var usageText string

func validArguments(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, arg := range args {
		if arg == "" {
			return false
		}
	}
	switch args[0] {
	case "--selftest":
		return len(args) <= 2
	case "--registered":
		return len(args) == 3
	default:
		return len(args) >= 2 && !strings.HasPrefix(args[0], "-")
	}
}
