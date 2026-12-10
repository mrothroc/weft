package admissionstore

func resumeSettlementRecovery(v *RecoveryView, evidence RecoveryEvidence) error {
	if err := settlementControl(v.Submission); err != nil {
		return err
	}
	if len(evidence.Effects) != 1 {
		return ErrConflict
	}
	f, ok := evidence.Effects["resolve"]
	e := v.Submission.Effects["resolve"]
	if !ok || f.Result != "resume_receipt_reconciliation" || e.State != "intent" || e.Origin != ProviderSettlementOrigin || f.ID != e.ID || f.Digest != e.Digest {
		return ErrConflict
	}
	for kind, other := range v.Submission.Effects {
		if kind != "resolve" && other.State == "intent" {
			return ErrConflict
		}
	}
	e.Generation = v.Submission.Generation
	v.Submission.Effects["resolve"] = e
	v.Submission.RecoveryID = ""
	return nil
}
