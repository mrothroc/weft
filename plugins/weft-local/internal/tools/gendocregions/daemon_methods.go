package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func registeredDaemonMethods() ([]string, error) {
	// The store is lazy. Register the normal handlers with no project or store
	// path, then enumerate the keys without serving any requests.
	plugin, err := weftlocal.New("")
	if err != nil {
		return nil, err
	}
	defer func() { _ = plugin.Close() }()

	registry := pluginserver.NewRegistry()
	if _, err := pluginserver.RegisterStdioHandlers(registry, plugin, nil); err != nil {
		return nil, err
	}
	return registry.DaemonMethods(), nil
}

func writeDaemonMethods(out io.Writer, register func() ([]string, error)) error {
	methods, err := register()
	if err != nil {
		return fmt.Errorf("register weft-local daemon handlers: %w", err)
	}
	if len(methods) == 0 {
		return fmt.Errorf("weft-local registered no daemon methods")
	}

	slices.Sort(methods)
	var table strings.Builder
	table.WriteString("| Wire method |\n| --- |\n")
	for _, method := range methods {
		fmt.Fprintf(&table, "| `%s` |\n", method)
	}
	_, err = io.WriteString(out, table.String())
	return err
}
