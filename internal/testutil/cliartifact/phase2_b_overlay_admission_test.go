//go:build unix

package cliartifact

import (
	"bytes"
	"reflect"
	"testing"
)

func bAdmitOverlay(a bAdmission, target string, flags []string, overlay map[string][]byte) error {
	prefix := "tools/cli-test-build-context/"
	source := bGuardianSource(a.Pool, "")
	expected := []string{"build", "-p", "1"}
	sourceKey := "main.go"
	switch target {
	case "./tools/cli-test-build-context":
		if a.Package != "main" {
			return bRefusal("guard package mismatch")
		}
		if bytes.Equal(overlay[prefix+sourceKey], bGuardianSource(a.Pool, "@record")) {
			source = bGuardianSource(a.Pool, "@record")
		}
		if bytes.Equal(overlay[prefix+sourceKey], bGuardianSource(a.Pool, "@self")) {
			source = bGuardianSource(a.Pool, "@self")
		}
	case "./internal/testutil/cliartifact":
		if a.Package != "cliartifact" || len(overlay) != 1 || !bytes.Equal(overlay["internal/testutil/cliartifact/p2_b_guard_test.go"], bGuardBytes(a.Package, a.Pool, a.Nonce)) || !reflect.DeepEqual(flags, []string{"test", "-c", "-p", "1"}) {
			return bRefusal("unlisted merged-root guard recipe")
		}
		return nil
	case "./internal/cli/processtest":
		if a.Package != "processtest" {
			return bRefusal("guard package mismatch")
		}
		prefix = "internal/cli/processtest/"
		sourceKey = "p2_b_owner_test.go"
		source = []byte(bMergedOwnerProbe)
		expected = []string{"test", "-c", "-p", "1"}
	default:
		return bRefusal("unlisted compile target")
	}
	guardKey := "p2_fixture_entry_guard.go"
	if a.Package == "processtest" {
		guardKey = "p2_b_guard_test.go"
	}
	if len(overlay) != 2 || !bytes.Equal(overlay[prefix+guardKey], bGuardBytes(a.Package, a.Pool, a.Nonce)) || !bytes.Equal(overlay[prefix+sourceKey], source) || !reflect.DeepEqual(flags, expected) {
		return bRefusal("unlisted guard, payload, flags or source key")
	}
	return nil
}

func testBOverlayAdmission(t *testing.T) {
	a := bAdmission{Pool: "fixed-pool", Nonce: "fixed-nonce", Package: "main"}
	a.Guard = bGuardBytes(a.Package, a.Pool, a.Nonce)
	base := map[string][]byte{
		"tools/cli-test-build-context/p2_fixture_entry_guard.go": a.Guard,
		"tools/cli-test-build-context/main.go":                   bGuardianSource(a.Pool, ""),
	}
	flags := []string{"build", "-p", "1"}
	if err := bAdmitOverlay(a, "./tools/cli-test-build-context", flags, base); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"missing_guard", "changed_guard", "unlisted_source", "fanout", "flags", "target"} {
		t.Run(name, func(t *testing.T) {
			overlay := map[string][]byte{}
			for k, v := range base {
				overlay[k] = append([]byte(nil), v...)
			}
			args := append([]string(nil), flags...)
			target := "./tools/cli-test-build-context"
			switch name {
			case "missing_guard":
				delete(overlay, "tools/cli-test-build-context/p2_fixture_entry_guard.go")
			case "changed_guard":
				overlay["tools/cli-test-build-context/p2_fixture_entry_guard.go"] = []byte("changed")
			case "unlisted_source":
				overlay["extra.go"] = []byte("package main")
			case "fanout":
				overlay["tools/cli-test-build-context/main.go"] = []byte("arbitrary mutant")
			case "flags":
				args = []string{"build", "-p", "64"}
			case "target":
				target = "./unknown"
			}
			if err := bAdmitOverlay(a, target, args, overlay); err == nil {
				t.Fatal("admitted unguarded recipe: " + name)
			} else {
				t.Logf("WATCHED pre-compile refusal: %v", err)
			}
		})
	}
}
