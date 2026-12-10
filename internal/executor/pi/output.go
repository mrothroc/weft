package pi

import (
	"io"
	"strings"

	"wefthq.dev/weft/internal/redaction"
)

func (s *invocationStream) prepareOutput(environment []string) (func(io.Writer) io.WriteCloser, error) {
	var credentials []string
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || value == "" {
			continue
		}
		name = strings.ToUpper(name)
		// Pi can select any configured provider, including one from an extension.
		// Admit credential-shaped values from the actual child environment.
		if strings.HasSuffix(name, "_KEY") || strings.HasSuffix(name, "_TOKEN") ||
			strings.HasSuffix(name, "_SECRET") || strings.HasSuffix(name, "_PASSWORD") ||
			strings.HasSuffix(name, "_CREDENTIALS") || name == "AUTHORIZATION" {
			credentials = append(credentials, value)
		}
	}
	matcher, err := redaction.Environment(environment, credentials...)
	if err != nil {
		return nil, err
	}
	s.matcher = matcher
	return func(dst io.Writer) io.WriteCloser {
		return &diagnosticWriter{
			dst:    dst,
			stream: redaction.NewStreamWithOptions(matcher, redaction.StreamOptions{Patterns: true}),
		}
	}, nil
}

type diagnosticWriter struct {
	dst    io.Writer
	stream *redaction.Stream
}

func (w *diagnosticWriter) Write(p []byte) (int, error) {
	return len(p), w.write(w.stream.Push(string(p)))
}

func (w *diagnosticWriter) Close() error {
	return w.write(w.stream.Finish())
}

func (w *diagnosticWriter) write(records []string) error {
	for _, record := range records {
		if _, err := io.WriteString(w.dst, record); err != nil {
			return err
		}
	}
	return nil
}
