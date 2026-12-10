package daemonproto

import (
	"encoding/json"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func SupportedWorkerRunContract(version int) bool {
	return public.SupportedWorkerRunContract(version)
}
func WorkerBindingContractVersion(run executor.RunBinding) int {
	return public.WorkerBindingContractVersion(run)
}
func validateWorkerRunFrame(version int, run executor.RunBinding) error {
	return public.ValidateWorkerRunFrame(version, run)
}
func validateWorkerRunJSON(raw json.RawMessage, requireBinding ...bool) error {
	return public.ValidateWorkerRunJSON(raw, requireBinding...)
}
