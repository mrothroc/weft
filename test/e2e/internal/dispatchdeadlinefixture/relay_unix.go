//go:build unix

package dispatchdeadlinefixture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin/hostlifetime"
)

type relayState struct {
	mu                                        sync.Mutex
	held                                      transport.Request
	methods                                   map[string]string
	ready, captured, replied, release, resume chan struct{}
	releaseOnce, resumeOnce                   sync.Once
	reply                                     transport.Response
}

func (s *relayState) wait(ctx context.Context, event <-chan struct{}) error {
	select {
	case <-event:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func RunRelay() (resultErr error) {
	config, err := commandConfig()
	if err != nil {
		return err
	}
	if err := EnrollSelf(config, "relay"); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	cmd := exec.Command(config.Binary)
	cmd.Env, cmd.Stderr = os.Environ(), os.Stderr
	// Both the relay and its real plugin observe the host-owned read endpoint.
	if value := os.Getenv(hostlifetime.Env); value != "" {
		fd, err := strconv.Atoi(value)
		if err != nil || fd < 3 {
			return fmt.Errorf("invalid host lifetime descriptor %q", value)
		}
		lifetime := os.NewFile(uintptr(fd), "host-lifetime")
		defer func() { _ = lifetime.Close() }()
		duplicate, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return err
		}
		if duplicate < 0 {
			return fmt.Errorf("invalid duplicated host lifetime descriptor: %d", duplicate)
		}
		if err := unix.SetNonblock(duplicate, true); err != nil {
			_ = unix.Close(duplicate)
			return err
		}
		monitor := os.NewFile(uintptr(duplicate), "relay-host-lifetime")
		defer func() { _ = monitor.Close() }()
		cmd.ExtraFiles = []*os.File{lifetime}
		cmd.Env = replaceEnv(cmd.Env, hostlifetime.Env, "3")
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
	child, err := Start(config, cmd, "plugin")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, child.Stop()) }()
	go func() { <-child.Done; cancel() }()
	control, err := OpenControl(config.RelayControl, true, child.Done)
	if err != nil {
		return err
	}
	defer func() { cancel(); control.Close() }()
	s := &relayState{methods: map[string]string{}, ready: make(chan struct{}), captured: make(chan struct{}), replied: make(chan struct{}), release: make(chan struct{}), resume: make(chan struct{})}
	var stdoutMu sync.Mutex
	writeHost := func(raw []byte) error { stdoutMu.Lock(); defer stdoutMu.Unlock(); return writeRaw(os.Stdout, raw) }
	requests := make(chan error, 1)
	responses := make(chan error, 1)
	responsesDone := make(chan struct{})
	go func() {
		reader := transport.NewReader(os.Stdin)
		for {
			raw, err := reader.ReadFrame()
			if err != nil {
				requests <- err
				return
			}
			var request transport.Request
			if err := json.Unmarshal(raw, &request); err != nil {
				requests <- err
				return
			}
			if request.Type == transport.TypeRequest {
				s.mu.Lock()
				s.methods[request.RequestID] = request.Method
				s.mu.Unlock()
				if err := Record(config.Log, Event{Kind: "request", Direction: "host_to_relay", Method: request.Method, RequestID: request.RequestID, Deadline: request.Deadline}); err != nil {
					requests <- err
					return
				}
			}
			if request.Type == transport.TypeRequest && request.Component == "daemon" && request.Method == config.HoldMethod {
				if config.Smoke {
					response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID, Error: &transport.ProtocolError{Code: transport.ProtocolCodeInvalidRequest, Message: "deadline fixture run_contract refusal"}}
					encoded, err := json.Marshal(response)
					if err == nil {
						err = Record(config.Log, Event{Kind: "smoke_refusal", RequestID: request.RequestID, Method: request.Method, Code: response.Error.Code})
					}
					if err == nil {
						err = writeHost(encoded)
					}
					if err != nil {
						requests <- err
						return
					}
					continue
				}
				s.mu.Lock()
				first := s.held.RequestID == ""
				if first {
					s.held = request
				}
				s.mu.Unlock()
				if first {
					if err := Record(config.Log, Event{Kind: "awaiting_response", RequestID: request.RequestID, Method: request.Method, Deadline: request.Deadline}); err != nil {
						requests <- err
						return
					}
					close(s.captured)
					if err := s.wait(ctx, s.release); err != nil {
						requests <- err
						return
					}
					if err := writeRaw(input, raw); err != nil {
						requests <- err
						return
					}
					if err := Record(config.Log, Event{Kind: "released", Direction: "relay_to_plugin", RequestID: request.RequestID, Method: request.Method, Deadline: request.Deadline}); err != nil {
						requests <- err
						return
					}
					if err := s.wait(ctx, s.resume); err != nil {
						requests <- err
						return
					}
					continue
				}
			}
			if err := writeRaw(input, raw); err != nil {
				requests <- err
				return
			}
			if err := Record(config.Log, Event{Kind: "forwarded", Direction: "relay_to_plugin", RequestID: request.RequestID, Method: request.Method, Deadline: request.Deadline}); err != nil {
				requests <- err
				return
			}
		}
	}()
	go func() {
		defer close(responsesDone)
		reader := transport.NewReader(output)
		for {
			raw, err := reader.ReadFrame()
			if err != nil {
				responses <- err
				return
			}
			var response transport.Response
			if err := json.Unmarshal(raw, &response); err != nil {
				responses <- err
				return
			}
			if err := writeHost(raw); err != nil {
				responses <- err
				return
			}
			if response.Type == transport.TypeInitResponse {
				if err := Record(config.Log, Event{Kind: "handshake_done"}); err != nil {
					responses <- err
					return
				}
				close(s.ready)
			} else {
				s.mu.Lock()
				method := s.methods[response.RequestID]
				held := response.Type == transport.TypeResponse && response.RequestID != "" && response.RequestID == s.held.RequestID
				if held {
					s.reply = response
				}
				s.mu.Unlock()
				code := ""
				if response.Error != nil {
					code = response.Error.Code
				}
				if err := Record(config.Log, Event{Kind: "plugin_reply", Direction: "plugin_to_host", RequestID: response.RequestID, Method: method, Code: code}); err != nil {
					responses <- err
					return
				}
				if held {
					close(s.replied)
				}
			}
		}
	}()
	served := make(chan error, 1)
	servedDone := make(chan struct{})
	go func() {
		defer close(servedDone)
		served <- ServeControl(ctx, control, func(ctx context.Context, message Message) (any, error) {
			switch message.Op {
			case "ready":
				return nil, s.wait(ctx, s.ready)
			case "held":
				if err := s.wait(ctx, s.captured); err != nil {
					return nil, err
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.held, nil
			case "returned":
				return nil, Record(config.Log, Event{Kind: "host_call_returned"})
			case "release":
				s.releaseOnce.Do(func() { close(s.release) })
				return nil, nil
			case "reply":
				if err := s.wait(ctx, s.replied); err != nil {
					return nil, err
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.reply, nil
			case "resume":
				s.resumeOnce.Do(func() { close(s.resume) })
				return nil, Record(config.Log, Event{Kind: "resumed"})
			case "stop":
				return nil, nil
			default:
				return nil, fmt.Errorf("unknown relay command %q", message.Op)
			}
		})
	}()
	select {
	case <-ctx.Done():
	case err = <-requests:
		if !errors.Is(err, io.EOF) {
			return err
		}
	case err = <-responses:
		if !errors.Is(err, io.EOF) {
			return err
		}
	case err = <-served:
		if err != nil && ctx.Err() == nil {
			return err
		}
	}
	cancel()
	_ = input.Close()
	if err := child.Stop(); err != nil {
		return err
	}
	select {
	case <-responsesDone:
	case <-time.After(3 * time.Second):
		return fmt.Errorf("plugin output drain did not finish")
	}
	select {
	case <-servedDone:
	case <-time.After(3 * time.Second):
		return fmt.Errorf("relay control did not join")
	}
	return nil
}

func writeRaw(writer io.Writer, raw []byte) error {
	frame := append(append([]byte(nil), raw...), '\n')
	n, err := writer.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}

func replaceEnv(env []string, key, value string) []string {
	var result []string
	for _, entry := range env {
		if len(entry) > len(key) && entry[:len(key)+1] == key+"=" {
			continue
		}
		result = append(result, entry)
	}
	return append(result, key+"="+value)
}
