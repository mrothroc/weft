//go:build darwin || linux

package cli

import (
	"io"
	"os"
	"wefthq.dev/weft/internal/worker/logsink"

	"golang.org/x/sys/unix"
)

func workerEventWriter(out io.Writer) (func([]byte) (int, error), func() error) {
	// Capture must bypass dispatchFileWriter: F_DUPFD shares O_NONBLOCK flags
	// with the borrowed fd, so setting them there would break raw backpressure.
	if owned, err := logsink.OpenOwnedCapture("diagnostic"); err != nil {
		logsink.FailCapture()
		return nil, nil
	} else if owned != nil {
		return owned.Write, owned.Close
	}

	file, ok := out.(*os.File)
	if !ok {
		return nil, nil
	}
	writer, closeWriter, err := dispatchFileWriter(file)
	if err != nil {
		return nil, nil
	}
	poll, ok := writer.(*dispatchPollWriter)
	if !ok || poll.blocking {
		_ = closeWriter()
		return nil, nil
	}
	conn, err := poll.file.SyscallConn()
	if err != nil {
		_ = closeWriter()
		return nil, nil
	}
	return func(p []byte) (int, error) {
		var n int
		var writeErr error
		// Control does not wait for readiness. The owned descriptor is nonblocking;
		// do not use os.File.Write or RawConn.Write, which may wait in the poller.
		err := conn.Control(func(fd uintptr) { n, writeErr = unix.Write(int(fd), p) })
		if err != nil {
			return 0, err
		}
		if n < 0 {
			n = 0
		}
		return n, writeErr
	}, closeWriter
}
