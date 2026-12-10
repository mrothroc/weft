//go:build unix

package dispatchdeadlinefixture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type Config struct {
	Root, Home, DB, Binary, Log, Roster, Registry string
	Host, RuntimeRoot                             string
	RelayControl, DriverControl, EngineControl    string
	Task, HoldMethod, EngineWitness               string
	Smoke                                         bool
}

type Event struct {
	At                                                         time.Time
	Elapsed                                                    int64
	Kind, Direction, Method, RequestID, Deadline, Code, Detail string
	PID, PGID, Parent                                          int
	Group                                                      bool
}

var epoch = time.Now()
var eventMu sync.Mutex

func Record(path string, event Event) error {
	eventMu.Lock()
	defer eventMu.Unlock()
	event.At, event.Elapsed = time.Now().UTC(), time.Since(epoch).Nanoseconds()
	event.PID = os.Getpid()
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(append(raw, '\n'))
	return errors.Join(writeErr, f.Close())
}

func ReadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var config Config
	err = json.Unmarshal(raw, &config)
	return config, err
}

func WriteConfig(path string, config Config) error {
	raw, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0600) // #nosec G703 -- Configurations are beside copied fixture helpers or in the test's private evidence directory.
}

func EnrollSelf(config Config, kind string) error {
	// Production plugin/engine launchers filter inherited Git config. Restore
	// only in these test helpers; their production launchers remain unchanged.
	if err := SetGitMaintenanceEnv(nil); err != nil {
		return err
	}
	if err := os.Setenv("WEFT_E2E_DAEMON_REGISTRY", config.Registry); err != nil {
		return err
	}
	group, err := syscall.Getpgid(0)
	if err != nil {
		return err
	}
	if group != os.Getpid() {
		return fmt.Errorf("fixture %s requires its own process group: pid=%d pgid=%d", kind, os.Getpid(), group)
	}
	e2eutil.RecordDaemonGroup(group)
	return Record(config.Roster, Event{Kind: kind, PGID: group, Parent: os.Getppid(), Group: true})
}

// SetGitMaintenanceEnv normalizes every fixture launch. A nil command applies
// the same policy at test/helper entry, including after a production env filter.
// Discard inherited command-config overrides so there is exactly one pair.
func SetGitMaintenanceEnv(cmd *exec.Cmd) error {
	settings := [][2]string{{"GIT_CONFIG_COUNT", "1"}, {"GIT_CONFIG_KEY_0", "maintenance.auto"}, {"GIT_CONFIG_VALUE_0", "false"}}
	inherited := os.Environ()
	if cmd != nil && cmd.Env != nil {
		inherited = cmd.Env
	}
	var env []string
	for _, entry := range inherited {
		key, _, _ := strings.Cut(entry, "=")
		if key == "GIT_CONFIG_COUNT" || key == "GIT_CONFIG_PARAMETERS" || strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_") {
			if cmd == nil {
				if err := os.Unsetenv(key); err != nil {
					return err
				}
			}
			continue
		}
		env = append(env, entry)
	}
	for _, setting := range settings {
		if cmd == nil {
			if err := os.Setenv(setting[0], setting[1]); err != nil {
				return err
			}
		}
		env = append(env, setting[0]+"="+setting[1])
	}
	if cmd != nil {
		cmd.Env = env
	}
	return nil
}

// gitCommand keeps every fixture Git invocation from launching detached auto
// maintenance outside the recorded process hierarchy.
func gitCommand(args ...string) *exec.Cmd {
	return exec.Command("git", append([]string{"-c", "maintenance.auto=false"}, args...)...)
}

type Child struct {
	Cmd      *exec.Cmd
	Done     <-chan struct{}
	WaitErr  func() error
	ownGroup bool
}

func Start(config Config, cmd *exec.Cmd, kind string) (*Child, error) {
	if err := SetGitMaintenanceEnv(cmd); err != nil {
		return nil, err
	}
	done, waitErr, err := e2eutil.StartInProcessGroup(cmd)
	if err != nil {
		return nil, err
	}
	child := &Child{Cmd: cmd, Done: done, WaitErr: waitErr, ownGroup: true}
	// The parent records the child's PID, not its own emitter PID.
	if err := recordLaunch(config.Roster, cmd.Process.Pid, cmd.Process.Pid, true, kind); err != nil {
		return nil, errors.Join(err, child.Stop())
	}
	return child, nil
}

// Engine Git helpers remain in the already enrolled engine group. Each direct
// child still has its own Wait owner and PID record; it cannot retire that group.
func startInherited(config Config, cmd *exec.Cmd, kind string) (*Child, error) {
	group, err := syscall.Getpgid(0)
	if err != nil {
		return nil, err
	}
	if err := SetGitMaintenanceEnv(cmd); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	e2eutil.RecordDaemonGroup(group)
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	child := &Child{Cmd: cmd, Done: done, WaitErr: func() error { <-done; return waitErr }}
	if err := recordLaunch(config.Roster, cmd.Process.Pid, group, false, kind); err != nil {
		return nil, errors.Join(err, child.Stop())
	}
	return child, nil
}

func recordLaunch(path string, pid, pgid int, group bool, kind string) error {
	raw, err := json.Marshal(Event{At: time.Now().UTC(), Kind: kind, PID: pid, PGID: pgid, Parent: os.Getpid(), Group: group})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	return errors.Join(err, f.Close())
}

// processGroupWaitBound bounds how long Stop and Join wait for a recorded
// process group to disappear after its leader has been reaped. A group can
// briefly retain a zombie member after the leader exits (on Darwin,
// kill(-pgid, 0) answers EPERM for a zombie-only group), so a single probe is
// not a verdict; the wait polls ConfirmGone until the bound.
const processGroupWaitBound = 5 * time.Second

// processGroupWaitPoll is the interval between ConfirmGone probes in WaitGone.
const processGroupWaitPoll = 25 * time.Millisecond

// Stop owns only an unreaped direct child. It never walks the process table or
// signals a numeric PID after Wait has confirmed that the child exited.
func (c *Child) Stop() error {
	select {
	case <-c.Done:
	default:
		if err := c.Cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		grace := time.NewTimer(3 * time.Second)
		select {
		case <-c.Done:
			grace.Stop()
		case <-grace.C:
			if err := c.Cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				return err
			}
			select {
			case <-c.Done:
			case <-time.After(3 * time.Second):
				return fmt.Errorf("child %d did not join", c.Cmd.Process.Pid)
			}
		}
	}
	// The leader has joined, but its group can briefly retain zombie members
	// (Darwin answers kill(-pgid, 0) with EPERM for a zombie-only group), so wait
	// for the group to be provably empty instead of probing once.
	ctx, cancel := context.WithTimeout(context.Background(), processGroupWaitBound)
	defer cancel()
	return WaitGone(ctx, c.Cmd.Process.Pid, c.ownGroup)
}

func ConfirmGone(pid int, group bool) error {
	if pid <= 1 {
		return fmt.Errorf("invalid owned PID %d", pid)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("recorded PID %d survives or is unconfirmed: errno=%d (%v)", pid, errnoOf(err), err)
	}
	if group {
		if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("recorded group %d survives or is unconfirmed: errno=%d (%v)", pid, errnoOf(err), err)
		}
		e2eutil.UnrecordDaemonGroup(pid)
	}
	return nil
}

// errnoOf reports the syscall errno an error carries, or 0 for a nil error or a
// non-errno error. It exists so the confirmation message names the last observed
// errno even when the probe succeeded (errno 0): a live, signallable member is
// still a survivor.
func errnoOf(err error) syscall.Errno {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}
	return 0
}

// WaitGone checks only an explicitly recorded PID/group. It performs no census
// and no fallback signalling; unresolved survivors remain a test failure.
// Normal-return fallback reaping remains a tracked follow-up.
func WaitGone(ctx context.Context, pid int, group bool) error {
	ticker := time.NewTicker(processGroupWaitPoll)
	defer ticker.Stop()
	for {
		if err := ConfirmGone(pid, group); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ConfirmGone(pid, group)
		case <-ticker.C:
		}
	}
}

func Join(ctx context.Context, child *Child) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-child.Done:
		if err := child.WaitErr(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), processGroupWaitBound)
		defer cancel()
		return WaitGone(ctx, child.Cmd.Process.Pid, child.ownGroup)
	}
}

func commandConfig() (Config, error) {
	exe, err := os.Executable()
	if err != nil {
		return Config{}, err
	}
	return ReadConfig(filepath.Clean(exe) + ".json")
}
