package verification

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
)

// CheckLandReceipt checks the target's verification requirements against a
// receipt bound to the result's own complete policy.
func CheckLandReceipt(ctx context.Context, ref executor.WorkspaceResultRef, targetOID string, raw []byte) (err error) {
	repo, head := ref.RepositoryCommonDir, ref.HeadCommit
	defer func() {
		if err != nil {
			err = fmt.Errorf("target head %s: %w", targetOID, err)
		}
	}()
	target, err := loadLandReceiptPolicy(ctx, repo, targetOID, false)
	if err != nil {
		return fmt.Errorf("verification_policy_binding: %s: %w", standalonePolicyPath, err)
	}
	result, err := loadLandReceiptPolicy(ctx, repo, head, len(target.Commands) > 0 || target.qualifiedPrefix())
	if err != nil {
		return landPolicyBindingError(head, err)
	}
	qualified := target.Environment != nil || result.Environment != nil
	if len(target.Commands) == 0 && !qualified {
		return nil
	}
	requirement := "verification environment"
	if !qualified {
		requirement = strings.Join(target.Commands[0], " ")
	}

	receipt, err := decodeReceipt(raw)
	switch {
	case len(raw) == 0:
		err = errors.New("no receipt in the settled completion")
	case err != nil:
		err = fmt.Errorf("invalid receipt: %w", err)
	case receipt.ResultRef != ref:
		err = fmt.Errorf("receipt ref %q at head %s does not match retained ref %q", receipt.ResultRef.Branch, receipt.ResultRef.HeadCommit, ref.Branch)
	}
	if err != nil {
		return fmt.Errorf("no passing run of %q at result head %s: %w", requirement, head, err)
	}

	if qualified {
		validVersion := receipt.Version == 2 || (receipt.Version == 3 && result.qualifiedPrefix())
		if result.Environment == nil || !validVersion || !reflect.DeepEqual(receipt.Environment, result.identity()) {
			return fmt.Errorf("environment receipt does not match result head %s", head)
		}
		if err := result.Environment.preserves(target.Environment); err != nil {
			return err
		}
	} else if receipt.Version != 1 {
		return errors.New("unexpected environment receipt")
	}
	if receipt.Source != result.Source {
		return fmt.Errorf("no passing run of %q at result head %s: receipt policy source %q differs from %q",
			requirement, head, receipt.Source, result.Source)
	}
	if (len(target.Commands) > 0 || target.qualifiedPrefix()) && result.Source != target.Source {
		if qualified {
			return errors.New("environment policy source changed")
		}
		return fmt.Errorf("result head %s replaces the target's required standalone policy with %q", head, result.Source)
	}
	if target.qualifiedPrefix() {
		if !slices.Equal(target.GoTest, result.GoTest) {
			return errors.New("verification test prefix changed")
		}
		if target.TestTimeout != result.TestTimeout {
			return errors.New("verification test timeout changed")
		}
	}
	if result.qualifiedPrefix() {
		if len(target.Commands) != 0 || receipt.Build == nil {
			return errors.New("verification plan kind changed")
		}
		return nil
	}
	if err := checkResultCommands(result, receipt.Commands, head); err != nil {
		return err
	}
	next := 0
	for _, argv := range target.Commands {
		index := slices.IndexFunc(receipt.Commands[next:], func(command ReceiptCommand) bool {
			return slices.Equal(argv, command.Argv)
		})
		if index < 0 {
			return fmt.Errorf("no passing run of %q in target policy order at result head %s", strings.Join(argv, " "), head)
		}
		next += index + 1
	}
	return nil
}

func landPolicyBindingError(head string, err error) error {
	return fmt.Errorf("verification_policy_binding: %w", &PolicyBindingError{Path: standalonePolicyPath, Head: head, Err: err})
}

func checkResultCommands(policy Policy, commands []ReceiptCommand, head string) error {
	for i, argv := range policy.Commands {
		if i >= len(commands) || !slices.Equal(argv, commands[i].Argv) {
			return fmt.Errorf("no passing run of %q in the declared order at result head %s", strings.Join(argv, " "), head)
		}
		if rc := *commands[i].RC; rc != 0 {
			return fmt.Errorf("%q failed with exit %d at result head %s", strings.Join(argv, " "), rc, head)
		}
	}
	if len(commands) != len(policy.Commands) {
		return fmt.Errorf("receipt contains commands outside %s at result head %s", policy.Source, head)
	}
	return nil
}

func loadLandReceiptPolicy(ctx context.Context, repo, head string, includeWorkflowCommands bool) (Policy, error) {
	if !verificationOID(head) {
		return Policy{}, errors.New("verification requires a full commit object ID")
	}
	standalone, standaloneErr := committedPolicyFile(ctx, repo, head, standalonePolicyPath)
	workflow, err := committedPolicyFile(ctx, repo, head, workflowPolicyPath)
	if err != nil {
		return Policy{}, err
	}
	block, err := workflowVerificationBlock(workflowPolicyPath, workflow)
	if err != nil {
		return Policy{}, err
	}
	if block != nil {
		// The tier-one workflow block wins even if the standalone file is invalid.
		if !includeWorkflowCommands && !hasEnvironment(block) {
			return Policy{}, nil
		}
		policy, err := compileWorkflowPolicy(workflowPolicyPath, block)
		policy.Source = workflowPolicyPath
		return policy, err
	}
	if standaloneErr != nil || standalone == nil {
		return Policy{}, standaloneErr
	}
	return compileStandalonePolicy(standalonePolicyPath, standalone)
}
