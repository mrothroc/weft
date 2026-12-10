package plugin

import (
	"runtime"
	"testing"
)

func TestSelectPlatformBinary_MatchesPlatform(t *testing.T) {
	pm := &PackageManifest{
		Name:       "test",
		Version:    "1.0.0",
		EntryPoint: "fallback",
		Platforms: map[string]PlatformEntry{
			"darwin/arm64": {BinaryPath: "bin/darwin-arm64/plugin"},
			"linux/amd64":  {BinaryPath: "bin/linux-amd64/plugin"},
		},
	}

	got, err := selectPlatformBinaryForOS(pm, "darwin", "arm64")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "bin/darwin-arm64/plugin" {
		t.Errorf("got %q, want %q", got, "bin/darwin-arm64/plugin")
	}
}

func TestSelectPlatformBinary_FallsBackToEntryPoint(t *testing.T) {
	pm := &PackageManifest{
		Name:       "test",
		Version:    "1.0.0",
		EntryPoint: "universal-binary",
		Platforms: map[string]PlatformEntry{
			"linux/amd64": {BinaryPath: "bin/linux-amd64/plugin"},
		},
	}

	// Request a platform not in the map.
	got, err := selectPlatformBinaryForOS(pm, "windows", "amd64")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "universal-binary" {
		t.Errorf("got %q, want %q", got, "universal-binary")
	}
}

func TestSelectPlatformBinary_NoPlatformsUsesEntryPoint(t *testing.T) {
	pm := &PackageManifest{
		Name:       "test",
		Version:    "1.0.0",
		EntryPoint: "my-plugin",
	}

	got, err := selectPlatformBinaryForOS(pm, "darwin", "arm64")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "my-plugin" {
		t.Errorf("got %q, want %q", got, "my-plugin")
	}
}

func TestSelectPlatformBinary_CurrentPlatform(t *testing.T) {
	key := runtime.GOOS + "/" + runtime.GOARCH
	pm := &PackageManifest{
		Name:       "test",
		Version:    "1.0.0",
		EntryPoint: "fallback",
		Platforms: map[string]PlatformEntry{
			key: {BinaryPath: "bin/current-platform/plugin"},
		},
	}

	got, err := SelectPlatformBinary(pm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "bin/current-platform/plugin" {
		t.Errorf("got %q, want %q", got, "bin/current-platform/plugin")
	}
}
