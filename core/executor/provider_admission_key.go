package executor

// MissingProviderAdmissionKeyError is a fail-closed refusal of the pool decision
// selection operation. It does not prohibit ordinary execution of an older grant.
type MissingProviderAdmissionKeyError struct{}

func (*MissingProviderAdmissionKeyError) Error() string {
	return "pool selection requires provider admission key"
}
func (*MissingProviderAdmissionKeyError) Reason() string { return "missing_provider_admission_key" }
func RequireProviderAdmissionKey(run RunBinding) error {
	if run.Placement == "pool" && run.ProviderAdmissionKey == "" {
		return &MissingProviderAdmissionKeyError{}
	}
	return nil
}
