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
)

type OrdinaryScenario string

const (
	ContinuityCrash OrdinaryScenario = "continuity_crash"
	KeyCrash        OrdinaryScenario = "key_crash"
	InitializeCrash OrdinaryScenario = "initialize_crash"
	LazyOwnerHold   OrdinaryScenario = "lazy_owner_hold"
	LazyOwnerWait   OrdinaryScenario = "lazy_owner_wait"
	JournalSwap     OrdinaryScenario = "journal_swap"
	ForeignWitness  OrdinaryScenario = "foreign_witness"
	RotationHold    OrdinaryScenario = "rotation_hold"
	RotationTrace   OrdinaryScenario = "rotation_trace"
	HealthyOwner    OrdinaryScenario = "healthy_owner"
	ReadOnly        OrdinaryScenario = "read_only"
	NaturalRecord   OrdinaryScenario = "natural_record"
)

type DurabilityStage string
type KeyStage string
type InitializationStage string
type Occurrence uint8
type SQLControl string

const (
	Enrolling           DurabilityStage     = "enrolling"
	BeforeGenesis       DurabilityStage     = "before_genesis_commit"
	Prepared            DurabilityStage     = "prepared"
	DatabaseCommit      DurabilityStage     = "database_commit"
	Finalized           DurabilityStage     = "finalized"
	First               Occurrence          = 1
	Second              Occurrence          = 2
	KeySync             KeyStage            = "key_sync"
	DirectorySync       KeyStage            = "directory_sync"
	JournalCreated      InitializationStage = "journal_created"
	IdentityUncommitted InitializationStage = "identity_uncommitted"
	IdentityCommitted   InitializationStage = "identity_committed"
	DirectoryAllocated  InitializationStage = "directory_allocated"
	ExecDB              SQLControl          = "db"
	ExecConn            SQLControl          = "conn"
	ExecTx              SQLControl          = "tx"
)

type OrdinaryFault struct {
	Scenario                     OrdinaryScenario
	Durability                   DurabilityStage
	Occurrence                   Occurrence
	Key                          KeyStage
	Initialization               InitializationStage
	Path                         string
	SQL                          SQLControl
	RecorderRole, RecorderSource string
}

const scenarioEnv = "GO_WEFT_ENROLL_SCENARIO"
const launchParentEnv = "GO_WEFT_ENROLL_LAUNCH_PARENT_PID"

var ordinaryFaultEnv = []string{
	scenarioEnv, launchParentEnv,
	"GO_WEFT_ENROLL_FAULT", "GO_WEFT_ENROLL_FAULT_SECOND", "GO_WEFT_ENROLL_KEY_FAULT",
	"GO_WEFT_ENROLL_INIT_FAULT", "GO_WEFT_ENROLL_BARRIER", "GO_WEFT_ENROLL_WAITING",
	"GO_WEFT_ENROLL_SWAP", "GO_WEFT_FOREIGN_WITNESS", "GO_WEFT_ROTATION_BARRIER",
	"GO_WEFT_ROTATION_LOCK_TRACE", "GO_WEFT_ENROLL_DSN_TRACE", "GO_WEFT_ENROLL_SQL_EXEC_CONTROL",
	"GO_WEFT_ENROLL_CAUSE_TRACE", "GO_WEFT_NATURAL_EVENT_FILE", "GO_WEFT_NATURAL_ROLE",
	"GO_WEFT_NATURAL_SOURCE", "GO_WEFT_ENROLL_NESTED_OUTPUT",
	"GO_WEFT_ENROLL_OCCURRENCE_TRACE",
}

func clearFaultEnvironment(inputs Inputs) Inputs {
	for _, key := range ordinaryFaultEnv {
		inputs = inputs.WithEnv(key, nil)
	}
	for _, key := range walFaultEnv {
		inputs = inputs.WithEnv(key, nil)
	}
	return inputs
}

// EncodeOrdinaryFault derives a child-specific environment from immutable inputs.
func EncodeOrdinaryFault(inputs Inputs, fault OrdinaryFault) (Inputs, error) {
	remaining := fault
	remaining.Scenario = ""
	next := clearFaultEnvironment(inputs)
	set := func(key, value string) { next = next.WithEnv(key, &value) }
	path := func(key string) bool {
		set(key, fault.Path)
		remaining.Path = ""
		return filepath.IsAbs(fault.Path)
	}
	valid := true
	switch fault.Scenario {
	case "", JournalSwap, HealthyOwner:
	case ForeignWitness:
		if fault.Path != "" {
			valid = path("GO_WEFT_ENROLL_NESTED_OUTPUT")
		}
	case ContinuityCrash:
		switch fault.Durability {
		case Enrolling, BeforeGenesis:
			valid = fault.Occurrence == First
		case Prepared:
			valid = fault.Occurrence == Second
		case DatabaseCommit, Finalized:
			valid = fault.Occurrence == First || fault.Occurrence == Second
		default:
			valid = false
		}
		set("GO_WEFT_ENROLL_FAULT", string(fault.Durability))
		if fault.Occurrence == Second {
			set("GO_WEFT_ENROLL_FAULT_SECOND", "1")
		}
		if fault.Path != "" {
			valid = valid && path("GO_WEFT_ENROLL_OCCURRENCE_TRACE")
		}
		remaining.Durability, remaining.Occurrence = "", 0
	case KeyCrash:
		valid = fault.Key == KeySync || fault.Key == DirectorySync
		set("GO_WEFT_ENROLL_KEY_FAULT", string(fault.Key))
		remaining.Key = ""
	case InitializeCrash:
		switch fault.Initialization {
		case JournalCreated, IdentityUncommitted, IdentityCommitted, DirectoryAllocated:
		default:
			valid = false
		}
		set("GO_WEFT_ENROLL_INIT_FAULT", string(fault.Initialization))
		remaining.Initialization = ""
	case LazyOwnerHold:
		valid = path("GO_WEFT_ENROLL_BARRIER")
	case LazyOwnerWait:
		valid = path("GO_WEFT_ENROLL_WAITING")
	case RotationHold:
		valid = path("GO_WEFT_ROTATION_BARRIER")
	case RotationTrace:
		valid = path("GO_WEFT_ROTATION_LOCK_TRACE")
	case ReadOnly:
		valid = path("GO_WEFT_ENROLL_DSN_TRACE")
		switch fault.SQL {
		case "":
		case ExecDB, ExecConn, ExecTx:
			set("GO_WEFT_ENROLL_SQL_EXEC_CONTROL", string(fault.SQL))
		default:
			valid = false
		}
		remaining.SQL = ""
	case NaturalRecord:
		valid = path("GO_WEFT_NATURAL_EVENT_FILE") && fault.RecorderRole != "" && filepath.IsAbs(fault.RecorderSource)
		set("GO_WEFT_ENROLL_CAUSE_TRACE", fault.Path+".cause")
		set("GO_WEFT_NATURAL_ROLE", fault.RecorderRole)
		set("GO_WEFT_NATURAL_SOURCE", fault.RecorderSource)
		remaining.RecorderRole, remaining.RecorderSource = "", ""
	default:
		valid = false
	}
	if !valid || remaining != (OrdinaryFault{}) {
		return Inputs{}, fmt.Errorf("invalid enrollment fault selection %q", fault.Scenario)
	}
	for _, entry := range next.Environment {
		if strings.ContainsRune(entry, 0) {
			return Inputs{}, fmt.Errorf("invalid enrollment child environment")
		}
	}
	if fault.Scenario != "" {
		set(scenarioEnv, string(fault.Scenario))
		set(launchParentEnv, strconv.Itoa(os.Getpid()))
	}
	return next, nil
}

func FaultChild(t *testing.T, inputs Inputs, fault OrdinaryFault, marker string, args ...string) *exec.Cmd {
	t.Helper()
	child, err := EncodeOrdinaryFault(inputs, fault)
	if err != nil {
		t.Fatal(err)
	}
	return Child(t, child, marker, args...)
}

// This code is appended only to the generated sqliteuri overlay.
func scenarioScopeSource() string {
	return fmt.Sprintf(`
var enrollmentScenario = func() string {
 parent, err := enrollmentScopeStrconv.Atoi(os.Getenv(%q))
 if err != nil || parent != os.Getppid() {
  return ""
 }
 return os.Getenv(%q)
}()

func EnrollmentScenarioIs(s string) bool { return enrollmentScenario == s }
`, launchParentEnv, scenarioEnv)
}
