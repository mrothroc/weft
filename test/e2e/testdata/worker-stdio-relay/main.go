// The relay delays one real terminal request, without manufacturing responses.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

type config struct{ Binary, Barrier string }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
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
	cmd := exec.Command(c.Binary)
	cmd.Env = os.Environ()
	// Forward only the host's read endpoint. No relay-owned lifetime writer exists.
	if value := os.Getenv("WEFT_HOST_LIFETIME_FD"); value != "" {
		fd, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		if fd < 3 {
			return fmt.Errorf("invalid lifetime descriptor")
		}
		f := os.NewFile(uintptr(fd), "host-lifetime")
		cmd.ExtraFiles = []*os.File{f}
		cmd.Env = append(cmd.Env, "WEFT_HOST_LIFETIME_FD=3")
		defer func() { _ = f.Close() }()
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { _ = cmd.Process.Kill() }()
	var mu sync.Mutex
	methods := map[string]string{}
	mark := func(name string) error { return os.WriteFile(filepath.Join(c.Barrier, name), []byte("ready"), 0600) }
	requests := make(chan error, 1)
	go func() {
		defer func() { _ = input.Close() }()
		reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(input)
		for {
			frame, err := reader.ReadFrame()
			if err != nil {
				requests <- err
				return
			}
			var envelope struct {
				Method, RequestID string
				Type              string
			}
			// request_id is not a case-folded spelling of RequestID.
			var req transport.Request
			if err := json.Unmarshal(frame, &envelope); err != nil {
				requests <- err
				return
			}
			if envelope.Type == transport.TypeRequest {
				if err := json.Unmarshal(frame, &req); err != nil {
					requests <- err
					return
				}
				mu.Lock()
				methods[req.RequestID] = req.Method
				mu.Unlock()
				if req.Method == "worker_complete" {
					if err := mark("terminal-held"); err != nil {
						requests <- err
						return
					}
					for {
						if _, err := os.Stat(filepath.Join(c.Barrier, "release")); err == nil {
							break
						}
						time.Sleep(5 * time.Millisecond)
					}
				}
			}
			if err := writer.WriteFrame(json.RawMessage(frame)); err != nil {
				requests <- err
				return
			}
		}
	}()
	reader, writer := transport.NewReader(output), transport.NewWriter(os.Stdout)
	for {
		frame, err := reader.ReadFrame()
		if err != nil {
			_ = input.Close()
			waitErr := cmd.Wait()
			if errors.Is(err, io.EOF) {
				return waitErr
			}
			return err
		}
		var resp transport.Response
		if err := json.Unmarshal(frame, &resp); err != nil {
			return err
		}
		mu.Lock()
		method := methods[resp.RequestID]
		mu.Unlock()
		if resp.Error == nil && (method == "worker_complete" || method == "worker_deregister") {
			if err := mark(method + "-accepted"); err != nil {
				return err
			}
		}
		if err := writer.WriteFrame(json.RawMessage(frame)); err != nil {
			return err
		}
	}
}
