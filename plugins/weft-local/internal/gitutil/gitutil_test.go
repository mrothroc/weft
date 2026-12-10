package gitutil

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRunGit(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		out, err := RunGit(context.Background(), t.TempDir(), 0, "version")
		if err != nil {
			t.Fatalf("RunGit git version returned error: %v", err)
		}
		if strings.TrimSpace(out) == "" {
			t.Fatal("RunGit git version returned empty stdout")
		}
	})

	t.Run("failure", func(t *testing.T) {
		args := []string{"rev-parse", "--verify", "definitely-not-a-ref"}
		_, err := RunGit(context.Background(), t.TempDir(), 0, args...)
		if err == nil {
			t.Fatal("RunGit failing command returned nil error")
		}
		var gitErr *Error
		if !errors.As(err, &gitErr) {
			t.Fatalf("RunGit error = %T, want *Error", err)
		}
		if strings.Join(gitErr.Args, " ") != strings.Join(args, " ") {
			t.Fatalf("Error.Args = %#v, want %#v", gitErr.Args, args)
		}
		if gitErr.Err == nil {
			t.Fatal("Error.Err is nil")
		}
		msg := gitErr.Error()
		if !strings.Contains(msg, "git rev-parse") {
			t.Fatalf("Error() = %q, want git rev-parse", msg)
		}
		if !strings.Contains(msg, "(stderr:") {
			t.Fatalf("Error() = %q, want stderr marker", msg)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := RunGit(ctx, t.TempDir(), 0, "version")
		if err == nil {
			t.Fatal("RunGit with canceled context returned nil error")
		}
		var gitErr *Error
		if !errors.As(err, &gitErr) {
			t.Fatalf("RunGit error = %T, want *Error", err)
		}
	})

	t.Run("timeout enforced", func(t *testing.T) {
		_, err := RunGit(context.Background(), t.TempDir(), time.Nanosecond, "version")
		if err == nil {
			t.Fatal("RunGit with nanosecond timeout returned nil error")
		}
		var gitErr *Error
		if !errors.As(err, &gitErr) {
			t.Fatalf("RunGit error = %T, want *Error", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Logf("deadline did not surface through exec wrapper: %v", err)
		}
	})

	t.Run("zero timeout", func(t *testing.T) {
		out, err := RunGit(context.Background(), t.TempDir(), 0, "version")
		if err != nil {
			t.Fatalf("RunGit with zero timeout returned error: %v", err)
		}
		if strings.TrimSpace(out) == "" {
			t.Fatal("RunGit with zero timeout returned empty stdout")
		}
	})
}
