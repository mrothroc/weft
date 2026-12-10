//go:build !linux && !darwin

package executor

import "wefthq.dev/weft/core/process"

const ArtifactPlatformSupported = false

type ArtifactFiles struct{}

func PrepareArtifactFiles(string, []process.OutputArtifact) (*ArtifactFiles, error) {
	return nil, ArtifactFailure("ARTIFACT_PLATFORM_UNSUPPORTED", nil)
}
func (*ArtifactFiles) Close()                                                     {}
func (*ArtifactFiles) CreatedDirectories() []string                               { return nil }
func (*ArtifactFiles) RecoveryObservations(bool) ([]ArtifactRecoveryOutput, bool) { return nil, false }
func (*ArtifactFiles) Collect() ([]ArtifactFile, error) {
	return nil, ArtifactFailure("ARTIFACT_PLATFORM_UNSUPPORTED", nil)
}
