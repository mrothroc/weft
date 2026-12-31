package verification

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestDeclaredVerificationBoundReceipt(t *testing.T) {
	root, ref := committedVerificationFixture(t)
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, ResultRef: &ref})
	if err != nil || !result.CheckSucceeded {
		t.Fatalf("expected pass on committed result: %+v, %v", result, err)
	}
	receipt, err := DecodeReceipt(result.Evidence)
	if err != nil || receipt.ResultRef != ref || receipt.Source != standalonePolicyPath {
		t.Fatalf("expected receipt bound to the result: %+v, %v", receipt, err)
	}
	for i, want := range [][]string{{"./check", "first arg"}, {"./check", "second"}} {
		if i >= len(receipt.Commands) || !reflect.DeepEqual(receipt.Commands[i].Argv, want) ||
			receipt.Commands[i].RC == nil || *receipt.Commands[i].RC != 0 {
			t.Fatalf("expected ordered argv and explicit rc, got %+v", receipt.Commands)
		}
	}
	for _, replacement := range []string{"", `,"rc":null`, `,"rc":3`} {
		raw := bytes.Replace(result.Evidence, []byte(`,"rc":0`), []byte(replacement), 1)
		if _, err := DecodeReceipt(raw); err == nil {
			t.Fatalf("invalid exit qualified: %s", raw)
		}
	}
	input := VerificationInput{Root: root}
	local, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !local.CheckSucceeded || len(local.Evidence) != 0 {
		t.Fatalf("authoring check returned managed evidence: %+v, %v", local, err)
	}
}

func TestBoundPrivateCheckoutRetainsSourceReceipt(t *testing.T) {
	source, ref := committedVerificationFixture(t)
	slot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(slot, "execution.git")
	tree := filepath.Join(slot, "tree")
	runGit(t, source, "clone", "--bare", "--no-local", source, store)
	runGit(t, store, "worktree", "add", tree, strings.TrimPrefix(ref.Branch, "refs/heads/"))
	input := VerificationInput{Root: tree, ResultRef: &ref, CheckoutCommonDir: store}
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	receipt, decodeErr := DecodeReceipt(result.Evidence)
	if err != nil || decodeErr != nil || receipt.ResultRef != ref || receipt.ResultRef.RepositoryCommonDir != filepath.Join(source, ".git") {
		t.Fatalf("expected retained source receipt: %+v, %v, %v", receipt, err, decodeErr)
	}
	input.CheckoutCommonDir = ref.RepositoryCommonDir
	result, err = (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err == nil || !strings.Contains(err.Error(), "verification checkout differs") || len(result.Evidence) != 0 {
		t.Fatalf("wrong store qualified: %+v, %v", result, err)
	}
}

func TestDeclaredVerificationBoundPolicyRefusesShadow(t *testing.T) {
	root, ref := committedVerificationFixture(t)
	writeFile(t, filepath.Join(root, ".weft", "process.yaml"), commandPolicyWorkflow+"verification: {}\n")
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, ResultRef: &ref})
	if err == nil || !strings.Contains(err.Error(), ".weft/process.yaml") || len(result.Evidence) != 0 {
		t.Fatalf("ignored workflow shadow qualified: %+v, %v", result, err)
	}
}

func TestDeclaredVerificationBoundPolicyIgnoresReplacement(t *testing.T) {
	root, ref := committedVerificationFixture(t)
	writeFile(t, filepath.Join(root, standalonePolicyPath), "verification: {commands: [[./check, replacement]]}\n")
	runGit(t, root, "add", standalonePolicyPath)
	runGit(t, root, "commit", "-m", "alternative")
	replacement := selectionGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "reset", "--hard", ref.HeadCommit)
	runGit(t, root, "replace", ref.HeadCommit, replacement)
	if original := selectionGit(t, root, "show", "HEAD:"+standalonePolicyPath); !strings.Contains(original, "replacement") {
		t.Fatalf("replacement control did not change ordinary Git lookup: %s", original)
	}
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, ResultRef: &ref})
	receipt, decodeErr := DecodeReceipt(result.Evidence)
	if err != nil || decodeErr != nil || len(receipt.Commands) != 2 || receipt.Commands[0].Argv[1] != "first arg" {
		t.Fatalf("replacement changed the effective commands: %+v, %v, %v", receipt, err, decodeErr)
	}
}

func TestDeclaredVerificationBoundReceiptRejectsTrackedDrift(t *testing.T) {
	root, ref := committedVerificationFixture(t)
	writeFile(t, filepath.Join(root, "check"), "#!/bin/sh\nprintf 'modified\n' >> .gitignore\n")
	runGit(t, root, "add", "check")
	runGit(t, root, "commit", "-m", "checker mutates tracked file")
	ref.HeadCommit = selectionGit(t, root, "rev-parse", "HEAD")
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, ResultRef: &ref})
	if err == nil || !strings.Contains(err.Error(), "tracked changes") || len(result.Evidence) != 0 {
		t.Fatalf("tracked drift earned qualifying evidence: %+v, %v", result, err)
	}
}

func committedVerificationFixture(t *testing.T) (string, executor.WorkspaceResultRef) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init")
	runGit(t, root, "config", "user.name", "Fixture")
	runGit(t, root, "config", "user.email", "fixture@example.invalid")
	runGit(t, root, "config", "commit.gpgsign", "false")
	runGit(t, root, "config", "core.hooksPath", "/dev/null")
	writeFile(t, filepath.Join(root, ".gitignore"), ".weft/process.yaml\n")
	runGit(t, root, "add", ".gitignore")
	runGit(t, root, "commit", "-m", "base")
	base := selectionGit(t, root, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(root, "check"), "#!/bin/sh\nexit 0\n")
	writeFile(t, filepath.Join(root, standalonePolicyPath), "verification: {commands: [[./check, 'first arg'], [./check, second]]}\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "result")
	return root, executor.WorkspaceResultRef{
		RepositoryCommonDir: filepath.Join(root, ".git"),
		Branch:              selectionGit(t, root, "symbolic-ref", "HEAD"),
		BaseCommit:          base,
		HeadCommit:          selectionGit(t, root, "rev-parse", "HEAD"),
	}
}

func TestVerificationBoundEnvironmentCannotBeHidden(t *testing.T) {
	input := qualifiedFixture(t, workflowPolicyPath)
	writeFile(t, filepath.Join(input.Root, workflowPolicyPath), commandPolicyWorkflow+"verification: {commands: [[./check]]}\n")
	if _, err := LoadBoundPolicy(t.Context(), input.Root, input.ResultRef.HeadCommit); err == nil {
		t.Fatal("live workflow hid committed environment")
	}
}

func TestVerificationBoundEnvironmentRejectsPostCommandDrift(t *testing.T) {
	input := qualifiedFixture(t, workflowPolicyPath)
	writeFile(t, filepath.Join(input.Root, "check"), "#!/bin/sh\necho changed >> .gitignore\n")
	runGit(t, input.Root, "commit", "-am", "mutating checker")
	input.ResultRef.HeadCommit = selectionGit(t, input.Root, "rev-parse", "HEAD")
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err == nil || !strings.Contains(err.Error(), "tracked changes") || result.CheckSucceeded || len(result.Evidence) != 0 {
		t.Fatalf("qualified workflow accepted tracked drift: %+v %v", result, err)
	}
}
