//go:build unix

package dispatchdeadlinefixture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// Control uses atomic, bounded FIFO messages. O_RDWR keepers avoid blocking
// open, so EOF is deliberately not used as evidence that a peer is alive.
type Control struct {
	in, out  int
	callLock chan struct{}
	seq      uint64
	peer     <-chan struct{}
	dir      string
}

type Message struct {
	Seq     uint64
	Op      string
	Key     string          `json:",omitempty"`
	Body    json.RawMessage `json:",omitempty"`
	Error   string          `json:",omitempty"`
	Payload string          `json:",omitempty"`
}

// POSIX guarantees atomic FIFO writes of at least 512 bytes, including Darwin.
const controlLimit = 512

func CreateControl(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	for _, name := range []string{"commands", "replies"} {
		if err := unix.Mkfifo(filepath.Join(dir, name), 0600); err != nil {
			return err
		}
	}
	return nil
}

func OpenControl(dir string, server bool, peer <-chan struct{}) (*Control, error) {
	input, output := "replies", "commands"
	if server {
		input, output = output, input
	}
	in, err := unix.Open(filepath.Join(dir, input), unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	out, err := unix.Open(filepath.Join(dir, output), unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Close(in)
		return nil, err
	}
	return &Control{in: in, out: out, peer: peer, dir: dir, callLock: make(chan struct{}, 1)}, nil
}

func (c *Control) Close() { _ = unix.Close(c.in); _ = unix.Close(c.out) }

func (c *Control) ready(ctx context.Context, fd int, events int16) error {
	if fd < 0 || fd > math.MaxInt32 {
		return fmt.Errorf("control descriptor outside poll range: %d", fd)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-c.peer:
			return fmt.Errorf("control peer exited")
		default:
		}
		poll := []unix.PollFd{{Fd: int32(fd), Events: events}}
		_, err := unix.Poll(poll, 25)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if poll[0].Revents&(unix.POLLERR|unix.POLLNVAL|unix.POLLHUP) != 0 {
			return fmt.Errorf("control descriptor closed")
		}
		if poll[0].Revents&events != 0 {
			return nil
		}
	}
}

func (c *Control) Send(ctx context.Context, message Message) error {
	raw, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(raw)+1 > controlLimit {
		if len(raw) > 1<<20 {
			return fmt.Errorf("control payload too large")
		}
		file, err := os.CreateTemp(c.dir, "payload-")
		if err != nil {
			return err
		}
		_, writeErr := file.Write(raw)
		closeErr := file.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		raw, err = json.Marshal(Message{Seq: message.Seq, Payload: filepath.Base(file.Name())})
		if err != nil {
			return err
		}
	}
	raw = append(raw, '\n')
	if len(raw) > controlLimit {
		return fmt.Errorf("control reference exceeds atomic bound")
	}
	for {
		if err := c.ready(ctx, c.out, unix.POLLOUT); err != nil {
			return err
		}
		n, err := unix.Write(c.out, raw)
		if err == unix.EAGAIN {
			continue
		}
		if err != nil {
			return err
		}
		if n != len(raw) {
			return fmt.Errorf("partial atomic control write: %d", n)
		}
		return nil
	}
}

func (c *Control) Receive(ctx context.Context) (Message, error) {
	var raw []byte
	for len(raw) < controlLimit {
		if err := c.ready(ctx, c.in, unix.POLLIN); err != nil {
			return Message{}, err
		}
		var b [1]byte
		n, err := unix.Read(c.in, b[:])
		if err == unix.EAGAIN {
			continue
		}
		if err != nil {
			return Message{}, err
		}
		if n == 0 {
			continue
		}
		if b[0] == '\n' {
			var message Message
			err := json.Unmarshal(raw, &message)
			if err == nil && message.Payload != "" {
				if filepath.Base(message.Payload) != message.Payload || !bytes.HasPrefix([]byte(message.Payload), []byte("payload-")) {
					return Message{}, fmt.Errorf("invalid control payload reference")
				}
				path := filepath.Join(c.dir, message.Payload)
				info, statErr := os.Lstat(path)
				if statErr != nil {
					return Message{}, statErr
				}
				if !info.Mode().IsRegular() || info.Size() > 1<<20 {
					return Message{}, fmt.Errorf("invalid control payload file")
				}
				payload, readErr := os.ReadFile(path)
				if readErr != nil {
					return Message{}, readErr
				}
				var decoded Message
				err = json.Unmarshal(payload, &decoded)
				_ = os.Remove(path)
				if err != nil {
					return Message{}, err
				}
				if decoded.Seq != message.Seq || decoded.Payload != "" {
					return Message{}, fmt.Errorf("invalid control payload sequence")
				}
				message = decoded
			}
			return message, err
		}
		raw = append(raw, b[0])
	}
	return Message{}, fmt.Errorf("oversized control message")
}

func (c *Control) Call(ctx context.Context, op, key string, result any) error {
	select {
	case c.callLock <- struct{}{}:
		defer func() { <-c.callLock }()
	case <-ctx.Done():
		return ctx.Err()
	case <-c.peer:
		return fmt.Errorf("control peer exited")
	}
	c.seq++
	if err := c.Send(ctx, Message{Seq: c.seq, Op: op, Key: key}); err != nil {
		return err
	}
	response, err := c.Receive(ctx)
	if err != nil {
		return err
	}
	if response.Seq != c.seq {
		return fmt.Errorf("control sequence: got %d want %d", response.Seq, c.seq)
	}
	if response.Error != "" {
		return fmt.Errorf("%s: %s", op, response.Error)
	}
	if result != nil {
		return json.Unmarshal(response.Body, result)
	}
	return nil
}

func ServeControl(ctx context.Context, control *Control, handler func(context.Context, Message) (any, error)) error {
	for {
		request, err := control.Receive(ctx)
		if err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, 45*time.Second)
		body, err := handler(call, request)
		cancel()
		response := Message{Seq: request.Seq}
		if err != nil {
			response.Error = err.Error()
		} else {
			response.Body, err = json.Marshal(body)
			if err != nil {
				return err
			}
		}
		if len(response.Error) > 1500 {
			response.Error = response.Error[:1500]
		}
		if err := control.Send(ctx, response); err != nil {
			return err
		}
		if request.Op == "stop" {
			return nil
		}
	}
}

func ReadEvents(path string) ([]Event, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var events []Event
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, nil
}
