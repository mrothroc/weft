//go:build !linux && !darwin

package cliexec

func classifyLaunchNamespace(string) error { return unavailableGit("unsupported_path_binding", nil) }
