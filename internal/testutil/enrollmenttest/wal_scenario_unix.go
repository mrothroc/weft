//go:build unix

package enrollmenttest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type WALProtocol string
type WALMode string
type WALRole string
type DispatchFault string
type FDGuardMode string

const (
	WALBootstrap   WALProtocol = "wal_bootstrap"
	WALRecovery    WALProtocol = "wal_recovery"
	WALHandoff     WALProtocol = "wal_handoff"
	WALPreDatabase WALProtocol = "wal_pre_database"
	WALPublication WALProtocol = "wal_publication"

	WALAtomic                 WALMode = "atomic"
	WALEmpty                  WALMode = "empty"
	WALCombined               WALMode = "combined"
	WALBusy                   WALMode = "busy"
	WALForeign                WALMode = "foreign"
	WALPreparation            WALMode = "preparation"
	WALFilesystem             WALMode = "filesystem"
	WALHealthy                WALMode = "healthy"
	WALHealthyInitializeProof WALMode = "healthy_initialize_control"
	WALHealthyRecovery        WALMode = "healthy_recovery"
	WALActualUse              WALMode = "actual_use"
	WALRecoveryChain          WALMode = "recovery_chain"
	WALOwnerReceipt           WALMode = "owner_receipt"
	WALOwnerPending           WALMode = "owner_pending"
	WALNamespaceBusy          WALMode = "namespace_busy"
	WALNamespaceDeadline      WALMode = "namespace_deadline"
	WALNamespaceDirect        WALMode = "namespace_direct"
	WALNamespacePairRace      WALMode = "namespace_pair_race"
	WALDispatchRecovery       WALMode = "dispatch_recovery"
	WALOwnerHandoff           WALMode = "handoff"
	WALBeforeDirectory        WALMode = "before_directory"
	WALAfterDirectory         WALMode = "after_directory"
	WALAfterFile              WALMode = "after_file"
	WALAfterAnchor            WALMode = "after_anchor"
	WALContinuityPublication  WALMode = "continuity_publication"

	WALCreator        WALRole = "creator"
	WALLoser          WALRole = "loser"
	WALRecoveryPeer   WALRole = "recovery"
	WALPublisher      WALRole = "wal-publisher"
	WALIdentityReader WALRole = "identity-reader"
	WALDirectOpen     WALRole = "direct-open"
	WALDirectEffect   WALRole = "direct-effect"
	WALDispatch       WALRole = "dispatch"
	WALReader         WALRole = "reader"
	WALPending        WALRole = "pending"
	WALClassified     WALRole = "classified"

	DispatchAfterProvenance  DispatchFault = "after_provenance"
	DispatchAfterEligibility DispatchFault = "after_eligibility"
	DispatchQualified        DispatchFault = "qualified"

	GuardLiveOther       FDGuardMode = "live_other"
	GuardConcurrent      FDGuardMode = "concurrent"
	GuardAuthorityOpen   FDGuardMode = "authority_open"
	GuardAuthorityClosed FDGuardMode = "authority_closed"
	GuardClosedPending   FDGuardMode = "closed_pending"
)

type WALFault struct {
	Protocol                 WALProtocol
	Mode                     WALMode
	Role                     WALRole
	Dispatch                 DispatchFault
	CauseTrace, CounterTrace string
	FDGuard                  FDGuardMode
	GuardDB, CaptureTrace    string
}

var walFaultEnv = []string{
	"GO_WEFT_BOOT_MODE", "GO_WEFT_BOOT_ROLE", "GO_WEFT_ENROLL_RACE_ROLE", "GO_WEFT_DISPATCH_FAULT",
	"GO_WEFT_DISPATCH_QUALIFIED", "GO_WEFT_ENROLL_COUNTER_TRACE", "GO_WEFT_GUARD_MODE",
	"GO_WEFT_GUARD_CONCURRENT", "GO_WEFT_GUARD_DB", "GO_WEFT_GUARD_CAPTURE_TRACE",
}

func (f WALFault) valid(hasPipes bool) bool {
	if f.Protocol == "" {
		return f == (WALFault{})
	}
	if !hasPipes {
		return false
	}
	for _, path := range []string{f.CauseTrace, f.CounterTrace, f.GuardDB, f.CaptureTrace} {
		if path != "" && (!filepath.IsAbs(path) || strings.ContainsRune(path, 0)) {
			return false
		}
	}
	if f.FDGuard != "" {
		switch f.FDGuard {
		case GuardLiveOther, GuardConcurrent, GuardAuthorityOpen, GuardAuthorityClosed, GuardClosedPending:
			return f.Protocol == WALBootstrap && f.Mode == WALDispatchRecovery &&
				f.Dispatch == "" && f.Role == "" && f.GuardDB != "" && f.CounterTrace != "" && f.CaptureTrace != ""
		}
		return false
	}
	if f.GuardDB != "" || f.CaptureTrace != "" {
		return false
	}
	if f.Dispatch != "" && (f.Protocol != WALBootstrap || f.Mode != WALDispatchRecovery || f.Role != WALDispatch ||
		(f.Dispatch != DispatchAfterProvenance && f.Dispatch != DispatchAfterEligibility && f.Dispatch != DispatchQualified)) {
		return false
	}
	pair := f.Role == WALCreator || f.Role == WALLoser
	switch f.Protocol {
	case WALRecovery:
		return f.Mode == "" && (f.Role == WALCreator || f.Role == WALReader || f.Role == WALPending || f.Role == WALClassified)
	case WALHandoff:
		return f.Mode == WALOwnerHandoff && pair
	case WALPreDatabase:
		return (f.Mode == WALBeforeDirectory || f.Mode == WALAfterDirectory || f.Mode == WALAfterFile || f.Mode == WALAfterAnchor) && pair
	case WALPublication:
		return f.Mode == WALContinuityPublication && pair
	case WALBootstrap:
		switch f.Mode {
		case WALAtomic, WALEmpty, WALCombined, WALBusy, WALPreparation, WALOwnerReceipt, WALOwnerPending, WALNamespaceBusy, WALNamespaceDeadline, WALNamespaceDirect, WALNamespacePairRace:
			return pair
		case WALForeign, WALHealthy, WALHealthyInitializeProof:
			return f.Role == WALLoser
		case WALFilesystem:
			return f.Role == WALCreator
		case WALHealthyRecovery:
			return f.Role == WALRecoveryPeer || f.Role == WALLoser
		case WALActualUse:
			return f.Role == WALRecoveryPeer || f.Role == WALDirectOpen || f.Role == WALDirectEffect
		case WALRecoveryChain:
			return f.Role == WALPublisher || f.Role == WALRecoveryPeer || f.Role == WALCreator || f.Role == WALIdentityReader
		case WALDispatchRecovery:
			return f.Role == WALDispatch
		}
	}
	return false
}

// EncodeWALFault validates role and pipe ownership before preparing a scoped launch.
func EncodeWALFault(inputs Inputs, fault WALFault, hasPipes bool) (Inputs, error) {
	if !fault.valid(hasPipes) {
		return Inputs{}, fmt.Errorf("invalid enrollment WAL selection protocol=%q mode=%q role=%q", fault.Protocol, fault.Mode, fault.Role)
	}
	next := clearFaultEnvironment(inputs)
	if fault.Protocol == "" {
		return next, nil
	}
	set := func(key, value string) {
		if value != "" {
			next = next.WithEnv(key, &value)
		}
	}
	set(scenarioEnv, string(fault.Protocol))
	set(launchParentEnv, strconv.Itoa(os.Getpid()))
	if fault.Protocol == WALRecovery {
		set("GO_WEFT_ENROLL_RACE_ROLE", string(fault.Role))
	} else {
		set("GO_WEFT_BOOT_MODE", string(fault.Mode))
		set("GO_WEFT_BOOT_ROLE", string(fault.Role))
	}
	if fault.Dispatch == DispatchQualified {
		set("GO_WEFT_DISPATCH_QUALIFIED", "1")
	} else {
		set("GO_WEFT_DISPATCH_FAULT", string(fault.Dispatch))
	}
	set("GO_WEFT_ENROLL_CAUSE_TRACE", fault.CauseTrace)
	set("GO_WEFT_ENROLL_COUNTER_TRACE", fault.CounterTrace)
	set("GO_WEFT_GUARD_MODE", string(fault.FDGuard))
	set("GO_WEFT_GUARD_DB", fault.GuardDB)
	set("GO_WEFT_GUARD_CAPTURE_TRACE", fault.CaptureTrace)
	if fault.FDGuard == GuardConcurrent {
		set("GO_WEFT_GUARD_CONCURRENT", "1")
	}
	return next, nil
}

// ApplyWALFault keeps the encoded selection on this command, including callers
// that set up a specialized test re-exec instead of an enrollment CLI child.
func ApplyWALFault(t *testing.T, cmd *exec.Cmd, fault WALFault) {
	t.Helper()
	inputs := Inputs{Inputs: runtimepath.Inputs{Environment: cmd.Env}}
	next, err := EncodeWALFault(inputs, fault, len(cmd.ExtraFiles) == 2 && cmd.ExtraFiles[0] != nil && cmd.ExtraFiles[1] != nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = next.Environ()
}
