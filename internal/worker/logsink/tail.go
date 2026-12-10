package logsink

import "bytes"

// maxTailBackups bounds how many rotated files Tail will walk back through when
// the active file holds fewer than the requested number of lines.
const maxTailBackups = DefaultMaxBackups

// tailReadBlock is the chunk size for the backward read; Tail reads at most as
// many blocks as needed to gather n lines rather than loading the whole file.
const tailReadBlock = 64 << 10 // 64 KiB

// Tail returns the last n lines written to the log at path, followed by the
// crash-dump section when the worker left one (see TailWithCrash). The log is
// already redacted at write time, so those lines are safe to print.
//
// A missing active file with no backups is reported via os.IsNotExist so callers
// can render an actionable "no log for worker" message.
func Tail(path string, n int) ([]byte, error) {
	out, _, err := TailWithCrash(path, n)
	return out, err
}

// TailWithCrash returns the last n lines written to the log at path, then
// appends the worker's crash-dump section when one exists, and reports whether
// that section was included. The ordinary tail keeps its own n-line bound; the
// crash section is bounded by the same n independently, so a large dump cannot
// crowd the log out of the window a caller asked for.
func TailWithCrash(path string, n int) ([]byte, bool, error) {
	result, err := ReadTail(path, n, ReadOptions{})
	return result.Data, result.HasCrash, err
}

// appendCrashSection labels and appends the redacted crash bytes after the
// ordinary tail.
func appendCrashSection(tail, crash []byte) []byte {
	out := make([]byte, 0, len(tail)+len(crash)+len(CrashSectionHeader)+2)
	out = append(out, tail...)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	out = append(out, []byte("[diagnostic] | "+CrashSectionHeader+" |")...)
	out = append(out, '\n')
	out = append(out, crash...)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return out
}

// splitKeepingNewlines splits data into lines, each retaining its trailing
// newline (the final line keeps whatever terminator it had). An empty input
// yields no lines.
func splitKeepingNewlines(data []byte) [][]byte {
	var out [][]byte
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			out = append(out, data)
			break
		}
		out = append(out, data[:i+1])
		data = data[i+1:]
	}
	return out
}
