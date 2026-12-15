package verification

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

const maxReceiptBytes = 512 << 10

// Receipt is the passing declared-command evidence carried by a managed gate.
type Receipt struct {
	Environment *EnvironmentIdentity        `json:"environment,omitempty"`
	Version     int                         `json:"version"`
	Source      string                      `json:"source"`
	ResultRef   executor.WorkspaceResultRef `json:"result_ref"`
	Commands    []ReceiptCommand            `json:"commands"`
}

type ReceiptCommand struct {
	Argv []string `json:"argv"`
	RC   *int     `json:"rc"`
}

func encodeReceipt(source string, ref executor.WorkspaceResultRef, commands []ReceiptCommand, identity *EnvironmentIdentity) (json.RawMessage, error) {
	version := 1
	if identity != nil {
		version = 2
	}
	raw, err := json.Marshal(Receipt{Version: version, Environment: identity, Source: source, ResultRef: ref, Commands: commands})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeReceipt(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeReceipt validates the provider's payload. A caller must still verify
// the terminal delivery, result ref and the effective command plan.
func DecodeReceipt(raw []byte) (Receipt, error) {
	receipt, err := decodeReceipt(raw)
	if err != nil {
		return Receipt{}, err
	}
	if len(receipt.Commands) == 0 {
		return Receipt{}, errors.New("invalid declared verification receipt")
	}
	for _, command := range receipt.Commands {
		if *command.RC != 0 {
			return Receipt{}, errors.New("verification receipt requires an explicit zero exit for each command")
		}
	}
	return receipt, nil
}

// decodeReceipt also reads nonzero exits so admission can name a failed command.
func decodeReceipt(raw []byte) (Receipt, error) {
	var receipt Receipt
	if err := jsonstrict.Decode(raw, &receipt, jsonstrict.WithMaxBytes(maxReceiptBytes)); err != nil {
		return Receipt{}, err
	}
	ref := receipt.ResultRef
	var fields struct {
		Environment json.RawMessage `json:"environment"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil || !receipt.validIdentity(fields.Environment) {
		return Receipt{}, errors.New("invalid verification receipt version or environment")
	}
	if (receipt.Source != standalonePolicyPath && receipt.Source != workflowPolicyPath) ||
		ref.RepositoryCommonDir == "" || ref.Branch == "" || !verificationOID(ref.BaseCommit) || !verificationOID(ref.HeadCommit) ||
		receipt.Commands == nil {
		return Receipt{}, errors.New("invalid declared verification receipt")
	}
	for _, command := range receipt.Commands {
		if command.RC == nil || len(command.Argv) == 0 || strings.TrimSpace(command.Argv[0]) == "" {
			return Receipt{}, errors.New("verification receipt requires argv and an explicit exit for each command")
		}
	}
	return receipt, nil
}

func verificationOID(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && (len(data) == 20 || len(data) == 32) && value == strings.ToLower(value)
}
