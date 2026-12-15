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
	Commands    []ReceiptCommand            `json:"commands,omitempty"`
	Build       *ReceiptBuild               `json:"build,omitempty"`
}

// ReceiptBuild records the phases that actually ran. No test exit exists
// when package selection stopped after a successful build.
type ReceiptBuild struct {
	RC        *int   `json:"rc"`
	Selection string `json:"selection"`
	TestRC    *int   `json:"test_rc,omitempty"`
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
	return marshalReceipt(Receipt{Version: version, Environment: identity, Source: source, ResultRef: ref, Commands: commands})
}

func marshalReceipt(receipt Receipt) (json.RawMessage, error) {
	raw, err := json.Marshal(receipt)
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
	if receipt.Build == nil && len(receipt.Commands) == 0 {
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
		Commands    json.RawMessage `json:"commands"`
		Build       json.RawMessage `json:"build"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil || !receipt.validIdentity(fields.Environment) {
		return Receipt{}, errors.New("invalid verification receipt version or environment")
	}
	if (receipt.Source != standalonePolicyPath && receipt.Source != workflowPolicyPath) ||
		ref.RepositoryCommonDir == "" || ref.Branch == "" || !verificationOID(ref.BaseCommit) || !verificationOID(ref.HeadCommit) ||
		!receipt.validPlan(fields.Commands, fields.Build) {
		return Receipt{}, errors.New("invalid declared verification receipt")
	}
	for _, command := range receipt.Commands {
		if command.RC == nil || len(command.Argv) == 0 || strings.TrimSpace(command.Argv[0]) == "" {
			return Receipt{}, errors.New("verification receipt requires argv and an explicit exit for each command")
		}
	}
	return receipt, nil
}

func (r Receipt) validPlan(commands, build json.RawMessage) bool {
	if build == nil {
		return r.Commands != nil && (r.Environment == nil || r.Environment.Plan == "commands")
	}
	if commands != nil || r.Source != workflowPolicyPath || r.Version != 2 ||
		r.Environment == nil || r.Environment.Plan != "go_test" ||
		r.Build == nil || r.Build.RC == nil || *r.Build.RC != 0 {
		return false
	}
	switch r.Build.Selection {
	case "tested":
		return r.Build.TestRC != nil && *r.Build.TestRC == 0
	case "no_packages":
		// The decoder maps both null and absence to nil. Only absence is valid.
		var fields map[string]json.RawMessage
		return json.Unmarshal(build, &fields) == nil && fields["test_rc"] == nil
	default:
		return false
	}
}

func verificationOID(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && (len(data) == 20 || len(data) == 32) && value == strings.ToLower(value)
}
