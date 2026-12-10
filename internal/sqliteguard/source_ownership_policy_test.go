//go:build darwin || linux

package sqliteguard

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"errors"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

type sourceOwnershipInfo struct {
	os.FileInfo
	owner uint32
}

func (i sourceOwnershipInfo) Sys() any { return &syscall.Stat_t{Uid: i.owner} }
func TestM0SourceOwnershipFileAndDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	if err := os.WriteFile(path, []byte("existing source"), 0600); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"owned", "foreign-file", "foreign-directory", "unknown-owner"} {
		t.Run(name, func(t *testing.T) {
			inspect := func(actual string) (os.FileInfo, error) {
				info, e := os.Stat(actual)
				if e != nil {
					return nil, e
				}
				owner := uint32(7)
				if name == "foreign-file" && actual == resolved || name == "foreign-directory" && actual == filepath.Dir(resolved) {
					owner = 8
				}
				if name == "unknown-owner" {
					return unknownOwnershipInfo{info}, nil
				}
				return sourceOwnershipInfo{info, owner}, nil
			}
			err := sourceOwnershipPreflight(public.MethodMaintenanceSessionBegin, public.MaintenanceRequest{}, path, 7, inspect)
			if (err == nil) != (name == "owned") {
				t.Fatal("ownership gate", name, err)
			}
			if name != "owned" {
				var refusal *transport.ProtocolError
				if !errors.As(err, &refusal) || refusal.Code != "CONFLICT" || refusal.ErrorKind() != "maintenance_quiescence_unproven" {
					t.Fatal("ownership refusal was not typed", err)
				}
			}
		})
	}
}

type unknownOwnershipInfo struct{ os.FileInfo }

func (unknownOwnershipInfo) Sys() any { return nil }
func TestM0PublicPreflightChecksSourceOwnership(t *testing.T) {
	_, _, p := maintenanceSessionFixture(t)
	p.Payload.Format = "native-maintenance-m0-plan-v2"
	config := completePreflightConfig(t)
	if err := os.WriteFile(config.SourcePath, []byte("existing source"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := NewOwner(nil, config).PreflightMaintenance(public.MethodMaintenanceSessionBegin, p); err != nil {
		t.Fatal("operator-owned control", err)
	}
	// A non-file source cannot be certified; nil DB proves refusal precedes Begin.
	config.SourcePath = filepath.Dir(config.SourcePath)
	err := NewOwner(nil, config).PreflightMaintenance(public.MethodMaintenanceSessionBegin, p)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "CONFLICT" || refusal.ErrorKind() != "maintenance_quiescence_unproven" {
		t.Fatal("missing typed source ownership refusal", err)
	}
}
