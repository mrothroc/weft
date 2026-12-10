package daemonproto

import (
	"encoding/json"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

func SupportedWorkerRunContract(version int) bool {
	return version == 1 || version == WorkerRunContractVersion
}
func WorkerBindingContractVersion(run executor.RunBinding) int {
	if run.ProviderAdmissionKey != "" {
		return WorkerRunContractVersion
	}
	return 1
}
func ValidateWorkerRunFrame(version int, run executor.RunBinding) error {
	return validateWorkerRunFrame(version, run, "pool")
}

func validateWorkerRunFrame(version int, run executor.RunBinding, placement string) error {
	if !SupportedWorkerRunContract(version) || version == 1 && run.ProviderAdmissionKey != "" || version == 2 && (run.Placement != placement || strings.TrimSpace(run.ProviderAdmissionKey) == "") {
		return ErrorWithKind(CodeInvalidParams, "worker run binding contract mismatch", ErrorKindMalformedLease)
	}
	return nil
}

// ValidateWorkerRunFrameForPlacement enforces the named v2 binding and
// selected placement from the authenticated descriptor.
func ValidateWorkerRunFrameForPlacement(version int, run executor.RunBinding, expected PlacementProviderContractResult) error {
	if !validPlacementContract(expected, expected.Placement) || version != expected.WorkerRunContractVersion ||
		run.Validate() != nil || !validPlacementText(run.ProviderAdmissionKey, 512) {
		return ErrorWithKind(CodeInvalidParams, "named worker run binding contract mismatch", ErrorKindMalformedLease)
	}
	return validateWorkerRunFrame(version, run, expected.Placement)
}

// ValidateWorkerRunJSONForPlacement validates the exact v2 binding in an
// already operation-decoded frame. Its other fields belong to that codec.
func ValidateWorkerRunJSONForPlacement(raw json.RawMessage, expected PlacementProviderContractResult) error {
	fields, err := jsonstrict.Object(raw, []string{"run_binding", "run_contract_version"})
	if err != nil {
		return err
	}
	var binding executor.RunBinding
	if decodeNonNullPlacementObject(fields["run_binding"], &binding) != nil {
		return ErrorWithKind(CodeInvalidParams, "invalid named worker run binding", ErrorKindMalformedLease)
	}
	var version int
	if json.Unmarshal(fields["run_contract_version"], &version) != nil {
		return ErrorWithKind(CodeInvalidParams, "invalid named worker run version", ErrorKindMalformedLease)
	}
	return ValidateWorkerRunFrameForPlacement(version, binding, expected)
}

// Older echoes have no explicit version; they retain the closed v1 field set.
// The version is never used to enrich or downgrade an existing acquisition.
func ValidateWorkerRunJSON(raw json.RawMessage, requireBinding ...bool) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	binding, ok := fields["run_binding"]
	if !ok {
		if len(requireBinding) > 0 && requireBinding[0] {
			if v, exists := fields["run_contract_version"]; exists {
				var version int
				if string(v) == "null" || json.Unmarshal(v, &version) != nil || version != 1 {
					return Error(CodeInvalidParams, "versioned worker echo requires complete run binding")
				}
			}
		}
		return nil
	}
	var run executor.RunBinding
	if err := json.Unmarshal(binding, &run); err != nil {
		return err
	}
	var version int
	if v, ok := fields["run_contract_version"]; ok {
		if string(v) == "null" || json.Unmarshal(v, &version) != nil {
			return Error(CodeInvalidParams, "worker run contract must be an integer")
		}
	} else {
		version = 1
	}
	var source map[string]json.RawMessage
	if json.Unmarshal(binding, &source) != nil || source == nil {
		return Error(CodeInvalidParams, "worker run binding must be an object")
	}
	if key, exists := source["provider_admission_key"]; exists {
		var value string
		if version != 2 || string(key) == "null" || json.Unmarshal(key, &value) != nil || strings.TrimSpace(value) == "" {
			return Error(CodeInvalidParams, "provider admission key requires worker run contract 2")
		}
	}
	return ValidateWorkerRunFrame(version, run)
}
