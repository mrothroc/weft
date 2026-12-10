package main

import (
	"log"
	"os"

	"wefthq.dev/weft/internal/cli"
)

func main() {
	// Redirect log output to stderr so that stdout remains clean for JSON-RPC
	// when running in MCP mode.
	log.SetOutput(os.Stderr)
	cli.Execute()
}
