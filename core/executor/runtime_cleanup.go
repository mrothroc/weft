package executor

// verifyCredentials checks the workspace for leaked credential values.
// Returns nil if no security policy is set, no credentials are configured,
// or no leaks are found.
func (r *RunnerRuntime) verifyCredentials() error {
	r.mu.RLock()
	ws := r.workspace
	policy := r.securityPolicy
	r.mu.RUnlock()

	if ws == nil || ws.RootDir == "" || policy == nil || len(policy.Credentials) == 0 {
		return nil
	}

	credValues := make([]string, 0, len(policy.Credentials))
	for _, v := range policy.Credentials {
		credValues = append(credValues, v)
	}
	return VerifyNoCredentials(ws.RootDir, credValues)
}
