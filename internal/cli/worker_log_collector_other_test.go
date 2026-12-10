//go:build !darwin && !linux

package cli

func rotatingCollectorTestBoot() bool { return false }

func lifetimeCollectorTestBoot() bool { return false }

// TestMain is portable; capture fixture setup and completion are native-only.
func configureCaptureV2CollectorFixture() {}

func captureV2CollectorCompleted() {}
