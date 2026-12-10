package app

import (
	"fmt"
	"sort"
	"strings"

	"wefthq.dev/weft/internal/plugin"
)

// PluginStartupFailure retains one observed stdio boot failure.
type PluginStartupFailure struct {
	Plugin string
	Err    error
}

// PluginStartupError annotates a storage-provider refusal with observed boot
// failures. It does not imply that every failed plugin owned storage.
type PluginStartupError struct {
	Failures []PluginStartupFailure
}

func (e *PluginStartupError) Error() string {
	causes := e.Unwrap()
	messages := make([]string, len(causes))
	for i, cause := range causes {
		messages[i] = cause.Error()
	}
	return "plugin startup failures: " + strings.Join(messages, "; ")
}

// Unwrap preserves every original cause for errors.Is and errors.As.
func (e *PluginStartupError) Unwrap() []error {
	failures := append([]PluginStartupFailure(nil), e.Failures...)
	sort.Slice(failures, func(i, j int) bool { return failures[i].Plugin < failures[j].Plugin })
	causes := make([]error, 0, len(failures))
	for _, failure := range failures {
		if failure.Err != nil {
			causes = append(causes, fmt.Errorf("plugin %q: %w", failure.Plugin, failure.Err))
		}
	}
	return causes
}

// Collect after reconciliation, only when the existing storage guard refuses
// boot. Copy values so cleanup cannot change the returned diagnostic.
func collectPluginStartupFailures(plugins []*plugin.ManagedPlugin) *PluginStartupError {
	var failures []PluginStartupFailure
	for _, mp := range plugins {
		if mp == nil || mp.Discovered.Manifest == nil || mp.Discovered.Manifest.Transport != "stdio" || mp.State != plugin.StateFailed || mp.Error == nil {
			continue
		}
		failures = append(failures, PluginStartupFailure{Plugin: mp.Discovered.Manifest.Name, Err: mp.Error})
	}
	if len(failures) == 0 {
		return nil
	}
	sort.Slice(failures, func(i, j int) bool { return failures[i].Plugin < failures[j].Plugin })
	return &PluginStartupError{Failures: failures}
}
