//go:build unix

// The relay records byte-identical protocol streams and forwards only the
// host-owned lifetime reader. It never holds a lifetime writer or invents replies.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"wefthq.dev/weft/core/plugin/transport"
)

type config struct {
	Binary, Spool            string
	Args                     []string
	HoldRenewals             bool
	PauseMethod, PauseSocket string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// record replaces a marker atomically: renewals repeat until the hold is armed,
// and the test must never read a partly written acknowledgment.
func record(dir, name string, raw []byte) {
	tmp := filepath.Join(dir, "."+name+".tmp")
	if os.WriteFile(tmp, raw, 0600) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, name))
	}
}

func run() (result error) {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(exe + ".json")
	if err != nil {
		return err
	}
	var c config
	if err := json.Unmarshal(raw, &c); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(c.Spool, "provider-")
	if err != nil {
		return err
	}
	in, err := os.Create(filepath.Join(dir, "requests"))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, in.Close()) }()
	out, err := os.Create(filepath.Join(dir, "responses"))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, out.Close()) }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	binary, err := exec.LookPath(c.Binary)
	if err != nil {
		return err
	}
	cmd := exec.Command(binary, c.Args...)
	cmd.Args = append(cmd.Args, os.Args[1:]...)
	cmd.Env = os.Environ()
	if value := os.Getenv("WEFT_HOST_LIFETIME_FD"); value != "" {
		fd, err := strconv.Atoi(value)
		if err != nil || fd < 3 {
			return fmt.Errorf("invalid inherited lifetime reader")
		}
		reader := os.NewFile(uintptr(fd), "host-lifetime")
		defer func() { _ = reader.Close() }()
		cmd.ExtraFiles = []*os.File{reader}
		cmd.Env = append(cmd.Env, "WEFT_HOST_LIFETIME_FD=3")
		duplicate, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return err
		}
		if err := unix.SetNonblock(duplicate, true); err != nil {
			_ = unix.Close(duplicate)
			return err
		}
		monitor := os.NewFile(uintptr(duplicate), "relay-lifetime-monitor")
		defer func() { _ = monitor.Close() }()
		go func() { _, _ = io.Copy(io.Discard, monitor); cancel() }()

	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var methods sync.Map
	var granted atomic.Bool
	responseDone := make(chan struct{})
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		defer func() { _ = input.Close() }()
		reader := transport.NewReader(os.Stdin)
		writer := transport.NewWriter(input)
		var writeMu sync.Mutex
		forward := func(raw []byte) error {
			writeMu.Lock()
			defer writeMu.Unlock()
			return writer.WriteFrame(json.RawMessage(raw))
		}
		var paused sync.WaitGroup
		defer paused.Wait()
		tape := transport.NewWriter(in)
		for {
			if ctx.Err() != nil {
				return
			}
			raw, err := reader.ReadFrame()
			if err != nil {
				return
			}
			var req transport.Request
			if json.Unmarshal(raw, &req) != nil {
				return
			}
			if tape.WriteFrame(json.RawMessage(raw)) != nil {
				return
			}
			methods.Store(req.RequestID, req.Method)
			if c.PauseMethod != "" && req.Method == c.PauseMethod {
				paused.Add(1)
				go func(raw []byte) {
					defer paused.Done()
					conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: c.PauseSocket, Net: "unix"})
					if err != nil {
						cancel()
						return
					}
					defer func() { _ = conn.Close() }()
					stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
					defer stop()
					if err := json.NewEncoder(conn).Encode(map[string]any{"phase": "request_paused", "state": c.PauseMethod, "pid": os.Getpid(), "head": string(raw)}); err != nil {
						return
					}
					if _, err := bufio.NewReader(conn).ReadString('\n'); err == nil && ctx.Err() == nil {
						if forward(raw) != nil {
							cancel()
						}
					}
				}(append([]byte(nil), raw...))
				continue
			}

			// The test arms the hold once its engine is at the state boundary, so
			// worker startup never has to fit inside one lease TTL.
			hold := false
			if c.HoldRenewals {
				_, err := os.Stat(filepath.Join(c.Spool, "hold-renewals"))
				hold = err == nil
			}
			if hold && req.Method == "worker_lease" && granted.Load() {
				record(dir, "lease-poll-held", raw)
				continue
			}
			if hold && req.Method == "worker_renew" {
				record(dir, "renewal-held", raw)
				continue
			}
			if forward(raw) != nil {
				return
			}
		}
	}()
	go func() {
		defer close(responseDone)
		reader := transport.NewReader(output)
		host := transport.NewWriter(os.Stdout)
		tape := transport.NewWriter(out)
		for {
			if ctx.Err() != nil {
				return
			}
			raw, err := reader.ReadFrame()
			if err != nil {
				return
			}
			var response transport.Response
			if json.Unmarshal(raw, &response) != nil {
				return
			}
			if tape.WriteFrame(json.RawMessage(raw)) != nil {
				return
			}
			if method, ok := methods.Load(response.RequestID); ok && method == "worker_lease" && response.Error == nil {
				var lease struct {
					Token string `json:"lease_token"`
				}
				if json.Unmarshal(response.Result, &lease) == nil && lease.Token != "" {
					granted.Store(true)
				}
			}
			if method, ok := methods.Load(response.RequestID); ok && method == "worker_renew" && response.Error == nil {
				record(dir, "renewal-confirmed", raw)
			}
			if host.WriteFrame(json.RawMessage(raw)) != nil {
				return
			}
		}
	}()
	identity, err := json.Marshal(map[string]any{"pid": cmd.Process.Pid, "relay_pid": os.Getpid(), "parent_pid": os.Getppid(), "executable": c.Binary})
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "identity.json"), identity, 0600); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	signals, done := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	go func() {
		select {
		case signal := <-signals:
			_ = cmd.Process.Signal(signal)
		case <-done:
		}
	}()
	<-responseDone
	err = cmd.Wait()
	cancel()
	close(done)
	_ = os.Stdin.Close()
	<-copied
	joinedErr := os.WriteFile(filepath.Join(dir, "joined"), []byte(fmt.Sprint(err)), 0600)
	return errors.Join(err, joinedErr)
}
