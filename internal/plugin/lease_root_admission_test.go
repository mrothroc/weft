package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/redaction"
)

func TestLeaseRootAdmissionBudgetBeforePublicationChild(t *testing.T) {
	if os.Getenv("WEFT_ROOT_ADMISSION_PROBE") != "1" {
		return
	}
	// Use the real registry mutation method without a verifier listener: admission
	// must happen before an entry can be published, independently of socket access.
	registry := &LeaseRootRegistry{entries: make(map[string]*leaseRootEntry)}
	authority := &rootTestAuthority{deadline: time.Now().Add(time.Minute), done: make(chan struct{})}
	// Fill through the real admission path, reducing the literal size after
	// each refusal until even a minimum-length value cannot fit.
	for size, admitted := redaction.MaxSecretBytes, 0; ; {
		prefix := fmt.Sprintf("%xQ", admitted)
		value := prefix + strings.Repeat("Q", size-len(prefix))
		err := redaction.Issued.Admit(value)
		if err == nil {
			admitted++
			continue
		}
		var unsafe *redaction.UnsafeSecretError
		if admitted == 0 || !errors.As(err, &unsafe) || unsafe.Reason != "inventory_limit" {
			t.Fatal("fixture could not fill the inventory", err)
		}
		if size == redaction.MinEnvValueLen {
			break
		}
		size = max(size/2, redaction.MinEnvValueLen)
	}
	minted := false
	original := leaseRootRandom
	defer func() { leaseRootRandom = original }()
	leaseRootRandom = func() (string, error) { minted = true; return coreplugin.LeaseRootRandom() }
	ref, release, err := registry.RegisterLeaseRoot(context.Background(), t.TempDir(), authority, coreplugin.LeaseRootCorrelation{RunID: "run", ExecutionID: "execution", TaskID: "task"})
	if release != nil {
		defer release()
	}
	var unsafe *redaction.UnsafeSecretError
	if !minted || !errors.As(err, &unsafe) || unsafe.Reason != "inventory_limit" || ref.Reference != "" || len(registry.entries) != 0 {
		t.Fatalf("reference admission bypassed: minted=%t published=%t entries=%d typed=%t", minted, ref.Reference != "", len(registry.entries), errors.As(err, &unsafe))
	}
}
func TestLeaseRootAdmissionBudgetBeforePublication(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^TestLeaseRootAdmissionBudgetBeforePublicationChild$")
	keys := map[string]bool{}
	for _, key := range redaction.EnvKeys() {
		keys[key] = true
	}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !keys[key] {
			child.Env = append(child.Env, entry)
		}
	}
	child.Env = append(child.Env, "WEFT_ROOT_ADMISSION_PROBE=1")
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("real registry admission process: %v %s", err, out)
	}
}
