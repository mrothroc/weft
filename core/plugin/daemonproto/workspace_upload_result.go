package daemonproto

// WorkspaceUploadResult is the neutral reference to a workspace staged as an
// execution artifact by the active workspace provider.
type WorkspaceUploadResult struct {
	ArtifactURI     string            // opaque provider URI (scheme is the provider's business)
	SHA256          string            // hex-encoded SHA256 of the staged tarball
	ProviderOptions map[string]string // opaque options resolved with this artifact
}
