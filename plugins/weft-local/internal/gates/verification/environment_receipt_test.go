package verification

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLandReceiptAcceptsLegacyV1Receipt(t *testing.T) {
	root, ref := committedVerificationFixture(t)
	identity, err := json.Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(fmt.Sprintf(`{"version":1,"source":".weft/verification.yaml","result_ref":%s,"commands":[{"argv":["./check","first arg"],"rc":0},{"argv":["./check","second"],"rc":0}]}`, identity))
	if _, err := DecodeReceipt(raw); err != nil {
		t.Fatal(err)
	}
	if err := CheckLandReceipt(t.Context(), ref, ref.HeadCommit, raw); err != nil {
		t.Fatal(err)
	}
	if err := CheckLandReceipt(t.Context(), ref, ref.BaseCommit, nil); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, standalonePolicyPath), "verification: {commands: [[./check, second]]}\n")
	runGit(t, root, "commit", "-am", "subset")
	target := selectionGit(t, root, "rev-parse", "HEAD")
	if err := CheckLandReceipt(t.Context(), ref, target, raw); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"rc":3`, `"rc":null`, `"rc":0,"environment":{}`} {
		if err := CheckLandReceipt(t.Context(), ref, target, bytes.Replace(raw, []byte(`"rc":0`), []byte(bad), 1)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}

}

func qualifiedFixture(t *testing.T, file string) VerificationInput {
	t.Helper()
	root, ref := committedVerificationFixture(t)
	policy := "verification: {commands: [[./check]], environment: {required: [HOME, TMPDIR], image: build:stable, tools: {go: {exact: go1.2.3}}}}\n"
	if file == workflowPolicyPath {
		policy = commandPolicyWorkflow + policy
	}
	writeFile(t, filepath.Join(root, file), policy)
	runGit(t, root, "add", "-f", file)
	runGit(t, root, "commit", "-m", "qualified")
	ref.HeadCommit = selectionGit(t, root, "rev-parse", "HEAD")
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "go"), "#!/bin/sh\necho go version go1.2.3 system/arch\n")
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	return VerificationInput{Root: root, ResultRef: &ref}
}

func TestVerificationReceiptV2Bounds(t *testing.T) {
	full := Policy{Environment: &Environment{Required: declaredImports, Tools: map[string]string{"make": "1." + strings.Repeat("1", 30), "go": "go1.2." + strings.Repeat("1", 26)}, Image: strings.Repeat("a", 160)}}
	identity := full.identity()
	data, err := json.Marshal(identity)
	if err != nil || len(data) > 1024 || len(identity.summary()) > 512 {
		t.Fatalf("maximum identity: %d summary: %d %v", len(data), len(identity.summary()), err)
	}

	for _, file := range []string{standalonePolicyPath, workflowPolicyPath} {
		input := qualifiedFixture(t, file)
		ev, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
		if err != nil || !ev.CheckSucceeded {
			t.Fatalf("qualified pass: %v %+v", err, ev)
		}
		receipt, err := DecodeReceipt(ev.Evidence)
		if err != nil || receipt.Version != 2 {
			t.Fatalf("want v2: %v %s", err, ev.Evidence)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(ev.Evidence, &fields); err != nil {
			t.Fatal(err)
		}
		identity := fields["environment"]
		if len(identity) == 0 || len(identity) > 1024 || !bytes.Contains(identity, []byte("go1.2.3")) || !bytes.Contains(identity, []byte("image_unverifiable")) {
			t.Fatalf("identity = %s", identity)
		}
		ref := *input.ResultRef
		if err := CheckLandReceipt(t.Context(), ref, ref.HeadCommit, ev.Evidence); err != nil {
			t.Fatal(err)
		}
		imageOnly := Policy{Source: standalonePolicyPath, Commands: [][]string{{"./check"}}, Environment: &Environment{Image: "build"}}
		raw, err := encodeReceipt(imageOnly.Source, ref, []ReceiptCommand{{Argv: imageOnly.Commands[0], RC: new(0)}}, imageOnly.identity())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeReceipt(bytes.Replace(raw, []byte(`"plan":`), []byte(`"tools":null,"plan":`), 1)); err == nil {
			t.Fatal("accepted null tool requirements")
		}
		for _, bad := range [][]byte{
			bytes.Replace(ev.Evidence, []byte(`"version":2`), []byte(`"version":2,"version":2`), 1),
			bytes.Replace(ev.Evidence, []byte(`,"rc":0`), nil, 1),
			bytes.Replace(ev.Evidence, []byte(`"plan":"commands"`), []byte(`"plan":"other"`), 1),
			bytes.Replace(ev.Evidence, identity, append([]byte("{"+strings.Repeat(" ", 1024)), identity[1:]...), 1),
			bytes.Replace(ev.Evidence, identity, []byte("null"), 1),
			bytes.Replace(ev.Evidence, []byte(`"version":2`), []byte(`"version":1`), 1),
			bytes.Replace(ev.Evidence, []byte(`"version":2`), []byte(`"version":3`), 1),
			bytes.Replace(ev.Evidence, []byte(`"rc":0`), []byte(`"rc":1`), 1),
			append(bytes.Repeat([]byte(" "), maxReceiptBytes), ev.Evidence...),
		} {
			if _, err := DecodeReceipt(bad); err == nil {
				t.Error("invalid or oversized v2 accepted")
			}
		}
		for _, item := range []string{"go1.2.3", "TMPDIR", "build:stable"} {
			bad := bytes.Replace(ev.Evidence, []byte(item), []byte(item+"1"), 1)
			if err := CheckLandReceipt(t.Context(), ref, ref.HeadCommit, bad); err == nil {
				t.Errorf("admitted altered %s", item)
			}
		}
	}
}

func TestVerificationEnvironmentNoValues(t *testing.T) {
	input := qualifiedFixture(t, standalonePolicyPath)
	const secret = "sentinel-private-value"
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), secret))
	if err := os.Mkdir(os.Getenv("TMPDIR"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, exit := range []string{"0", "1"} {
		writeFile(t, filepath.Join(input.Root, "check"), "#!/bin/sh\necho \"$TMPDIR\"\necho \"$TMPDIR\" >&2\nexit "+exit+"\n")
		runGit(t, input.Root, "commit", "-am", "noisy check")
		input.ResultRef.HeadCommit = selectionGit(t, input.Root, "rev-parse", "HEAD")
		result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
		if err != nil || result.CheckSucceeded != (exit == "0") || result.Blocked != (exit == "1") {
			t.Fatalf("unexpected verdict %+v %v", result, err)
		}
		if strings.Contains(fmt.Sprintf("%+v %s", result, result.Evidence), secret) {
			t.Fatal("variable value recorded")
		}
	}
}

func TestVerificationEnvironmentTargetChanges(t *testing.T) {
	root, legacy := committedVerificationFixture(t)
	pass, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, ResultRef: &legacy})
	if err != nil || !pass.CheckSucceeded {
		t.Fatalf("legacy delivery: %v", err)
	}
	writeFile(t, filepath.Join(root, standalonePolicyPath), "verification: {commands: [[./check, second]], environment: {required: [HOME]}}\n")
	runGit(t, root, "commit", "-am", "add environment")
	target := selectionGit(t, root, "rev-parse", "HEAD")
	if err := CheckLandReceipt(t.Context(), legacy, target, pass.Evidence); err == nil || !strings.Contains(err.Error(), "environment") {
		t.Fatalf("v1 against qualified target: %v", err)
	}

	input := qualifiedFixture(t, standalonePolicyPath)
	ref := *input.ResultRef
	ev, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !ev.CheckSucceeded {
		t.Fatalf("no verified delivery: %v", err)
	}
	for _, tc := range []struct{ declaration, item string }{
		{"{required: [HOME]}", ""},
		{"{required: [GOCACHE]}", "GOCACHE"},
		{"{tools: {go: {exact: go1.2.4}}}", "go"},
		{"{image: build:next}", "image"},
	} {
		writeFile(t, filepath.Join(input.Root, standalonePolicyPath), "verification: {commands: [[./check]], environment: "+tc.declaration+"}\n")
		runGit(t, input.Root, "commit", "-am", "change target")
		head := selectionGit(t, input.Root, "rev-parse", "HEAD")
		err := CheckLandReceipt(t.Context(), ref, head, ev.Evidence)
		if tc.item == "" && err != nil || tc.item != "" && (err == nil || !strings.Contains(err.Error(), tc.item) || !strings.Contains(err.Error(), head)) {
			t.Fatalf("target %s: %v", tc.declaration, err)
		}
	}
}

func TestVerificationEnvironmentPolicyDigest(t *testing.T) {
	input := environmentFixture(t, standalonePolicyPath, "{required: [TMPDIR, HOME], image: build:stable}")
	first, err := loadVerificationPolicy(input.Root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadVerificationPolicy(environmentFixture(t, workflowPolicyPath, "{image: build:stable, required: [HOME, TMPDIR]}").Root)
	if err != nil {
		t.Fatal(err)
	}
	if first.identity().PolicyDigest == second.identity().PolicyDigest {
		t.Fatal("source omitted from digest")
	}
	second.Source = first.Source
	if first.identity().PolicyDigest != second.identity().PolicyDigest {
		t.Fatal("equivalent requirements must have equal digests")
	}
	second.Commands[0][0] = "other"
	if first.identity().PolicyDigest == second.identity().PolicyDigest {
		t.Fatal("argv omitted from digest")
	}
	first.Environment = nil
	raw, err := json.Marshal(first)
	if err != nil || bytes.Contains(raw, []byte("Environment")) {
		t.Fatalf("legacy policy encoding changed: %s %v", raw, err)
	}
}

func TestPrefixManagedReceipt(t *testing.T) {
	for _, tc := range []struct{ change, selection, calls string }{
		{"note", "no_packages", ""},
		{"pkg/change.go", "tested", "test -count=1 -timeout=6.3s -v ./pkg\n"},
		{"go.sum", "tested", "test -count=1 -timeout=6.3s -v ./...\n"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			input, bin := prefixFixture(t, tc.change)
			prefixLauncher(t, bin, "go1.2.3", `test "$GOCACHE" = cache-sentinel && test -z "$FIXTURE_OUTSIDE" || exit 3
 echo "$GOCACHE"`)
			ev, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
			if err != nil || !ev.CheckSucceeded || len(ev.Evidence) == 0 || !strings.Contains(ev.EnvironmentSummary, tc.selection) || strings.Contains(ev.EnvironmentSummary+string(ev.Evidence), "cache-sentinel") {
				t.Fatalf("missing qualified identity: %+v %v", ev, err)
			}
			if got := prefixCalls(t, bin); got != "version\nbuild ./...\n"+tc.calls {
				t.Fatalf("calls %q", got)
			}
			receipt, err := DecodeReceipt(ev.Evidence)
			if err != nil || receipt.Version != 2 || receipt.Environment.Plan != "go_test" || receipt.ResultRef != *input.ResultRef || len(receipt.Commands) != 0 {
				t.Fatalf("invalid receipt %+v %v", receipt, err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(ev.Evidence, &fields); err != nil {
				t.Fatal(err)
			}
			var build map[string]json.RawMessage
			if err := json.Unmarshal(fields["build"], &build); err != nil {
				t.Fatal(err)
			}
			if fields["commands"] != nil || string(build["rc"]) != "0" || string(build["selection"]) != fmt.Sprintf("%q", tc.selection) || (tc.selection == "tested" && string(build["test_rc"]) != "0") || (tc.selection == "no_packages" && build["test_rc"] != nil) {
				t.Fatalf("wrong build evidence %s", ev.Evidence)
			}
			ref := *input.ResultRef
			if err := CheckLandReceipt(t.Context(), ref, ref.HeadCommit, ev.Evidence); err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{`null`, `{}`, `{"selection":"tested","test_rc":0}`, `{"rc":1,"selection":"no_packages"}`, `{"rc":0,"selection":"no_packages","test_rc":0}`, `{"rc":0,"selection":"no_packages","test_rc":null}`, `{"rc":0,"selection":"tested"}`, `{"rc":0,"selection":"tested","test_rc":2}`, `{"rc":0,"selection":"unknown"}`} {
				invalid := bytes.Replace(ev.Evidence, fields["build"], []byte(bad), 1)
				if _, err := DecodeReceipt(invalid); err == nil {
					t.Errorf("accepted %s", bad)
				}
			}
			for _, bad := range []string{`"commands":null,`, `"commands":[],`, `"commands":[{"argv":["go"],"rc":0}],`} {
				if _, err := DecodeReceipt(append([]byte("{"+bad), ev.Evidence[1:]...)); err == nil {
					t.Error("accepted mixed evidence")
				}
			}
		})
	}
}

func TestPrefixAdmissionDigest(t *testing.T) {
	input, _ := prefixFixture(t, "note")
	ev, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !ev.CheckSucceeded {
		t.Fatalf("delivery %v", err)
	}
	ref := *input.ResultRef
	for _, replacement := range []string{strings.Replace(qualifiedPrefixPolicy, "7s", "8s", 1), strings.Replace(qualifiedPrefixPolicy, "-count=1", "-count=2", 1), "verification: {commands: [[./check]], environment: {required: [GOCACHE]}}\n"} {
		writeFile(t, filepath.Join(input.Root, workflowPolicyPath), commandPolicyWorkflow+replacement)
		runGit(t, input.Root, "commit", "-am", "change target")
		target := selectionGit(t, input.Root, "rev-parse", "HEAD")
		if err := CheckLandReceipt(t.Context(), ref, target, ev.Evidence); err == nil || !strings.Contains(err.Error(), target) {
			t.Fatalf("target mismatch accepted: %v", err)
		}
		policy, err := loadVerificationPolicy(input.Root)
		if err != nil {
			t.Fatal(err)
		}
		wrong := bytes.Replace(ev.Evidence, []byte(mustPrefixDigest(t, ev.Evidence)), []byte(policy.identity().PolicyDigest), 1)
		if err := CheckLandReceipt(t.Context(), ref, ref.HeadCommit, wrong); err == nil {
			t.Fatal("accepted substituted policy digest")
		}
	}
}

func mustPrefixDigest(t *testing.T, raw []byte) string {
	t.Helper()
	r, err := DecodeReceipt(raw)
	if err != nil {
		t.Fatal(err)
	}
	return r.Environment.PolicyDigest
}

func loginReceipt(t *testing.T, requirements string) VerificationInput {
	t.Helper()
	root, ref := committedVerificationFixture(t)
	writeFile(t, filepath.Join(root, standalonePolicyPath), "verification: {commands: [[./check]], environment: {image: build:stable"+requirements+"}}\n")
	runGit(t, root, "commit", "-am", "login requirements")
	ref.HeadCommit = selectionGit(t, root, "rev-parse", "HEAD")
	return VerificationInput{Root: root, ResultRef: &ref}
}

func checkedLoginReceipt(t *testing.T, input VerificationInput, want string) (Evaluation, *EnvironmentIdentity) {
	t.Helper()
	ev, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !ev.CheckSucceeded {
		t.Fatalf("expected pass: %v %+v", err, ev)
	}
	r, err := DecodeReceipt(ev.Evidence)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Environment.Present, ","); got != want {
		t.Errorf("present=%q want %q", got, want)
	}
	return ev, r.Environment
}

func TestVerificationReceipt_NoLoginName(t *testing.T) {
	for _, key := range []string{"USER", "LOGNAME"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	ev, _ := checkedLoginReceipt(t, loginReceipt(t, ""), "")
	if bytes.Contains(ev.Evidence, []byte(`"present"`)) {
		t.Fatal("unexpected present member")
	}
	for _, key := range []string{"USER", "LOGNAME"} {
		t.Run(key, func(t *testing.T) {
			input := environmentFixture(t, standalonePolicyPath, "{required: ["+key+"]}")
			expectRefusal(t, input, "missing_env", key)
			t.Setenv(key, "  ")
			expectRefusal(t, input, "missing_env", key)
		})
	}
}

func TestVerificationReceipt_LoginNames(t *testing.T) {
	for _, tc := range []struct{ required, want string }{{"USER", "USER"}, {"LOGNAME", "LOGNAME"}, {"USER, LOGNAME", "LOGNAME,USER"}} {
		t.Run(tc.want, func(t *testing.T) {
			input := loginReceipt(t, ", required: ["+tc.required+"]")
			t.Setenv("USER", "sentinel-one")
			t.Setenv("LOGNAME", "sentinel-two")
			ev, id := checkedLoginReceipt(t, input, tc.want)
			if strings.Contains(ev.EnvironmentSummary+string(ev.Evidence), "sentinel-") {
				t.Fatal("login value in evidence")
			}
			t.Setenv("USER", "other")
			t.Setenv("LOGNAME", "another")
			_, again := checkedLoginReceipt(t, input, tc.want)
			if id.PolicyDigest != again.PolicyDigest {
				t.Fatal("values changed digest")
			}
			for _, key := range []string{"USER", "LOGNAME"} {
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			ref := *input.ResultRef
			if err := CheckLandReceipt(t.Context(), ref, ref.HeadCommit, ev.Evidence); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(input.Root, standalonePolicyPath), "verification: {commands: [[./check]], environment: {required: [PATH]}}\n")
			runGit(t, input.Root, "commit", "-am", "new requirement")
			if err := CheckLandReceipt(t.Context(), ref, selectionGit(t, input.Root, "rev-parse", "HEAD"), ev.Evidence); err == nil {
				t.Fatal("admitted missing requirement")
			}
		})
	}
}
