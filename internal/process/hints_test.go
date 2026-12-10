package process

import "testing"

func TestHintResolver(t *testing.T) {
	hints := map[string]string{
		"task.create": "Task created. Next: claim it with tasks action=claim task_id={task_id}.",
		"task.claim":  "Task claimed. Log progress within {claim_timeout}.",
		"release.add": "Added task {task_id} to release {release_id} in project {project_id}.",
		"no.vars":     "This hint has no variable placeholders.",
		"mixed.vars":  "Known {task_id} and unknown {foo_bar} here.",
	}
	resolver := NewHintResolver(hints)

	t.Run("known key with variables returns interpolated string", func(t *testing.T) {
		got := resolver.Resolve("task.create", map[string]string{
			"task_id": "42",
		})
		want := "Task created. Next: claim it with tasks action=claim task_id=42."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("known key with no variables returns template as-is", func(t *testing.T) {
		got := resolver.Resolve("no.vars", nil)
		want := "This hint has no variable placeholders."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("unknown key returns empty string", func(t *testing.T) {
		got := resolver.Resolve("nonexistent.key", map[string]string{"task_id": "1"})
		if got != "" {
			t.Errorf("expected empty string for unknown key, got %q", got)
		}
	})

	t.Run("task_id replaced correctly", func(t *testing.T) {
		got := resolver.Resolve("task.create", map[string]string{
			"task_id": "99887766",
		})
		want := "Task created. Next: claim it with tasks action=claim task_id=99887766."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("claim_timeout replaced correctly", func(t *testing.T) {
		got := resolver.Resolve("task.claim", map[string]string{
			"claim_timeout": "30 minutes",
		})
		want := "Task claimed. Log progress within 30 minutes."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("unknown variable left as-is in output", func(t *testing.T) {
		got := resolver.Resolve("mixed.vars", map[string]string{
			"task_id": "123",
		})
		want := "Known 123 and unknown {foo_bar} here."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("nil vars map does not panic", func(t *testing.T) {
		got := resolver.Resolve("task.create", nil)
		want := "Task created. Next: claim it with tasks action=claim task_id={task_id}."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("multiple variables replaced in one hint", func(t *testing.T) {
		got := resolver.Resolve("release.add", map[string]string{
			"task_id":    "55",
			"release_id": "v1.0",
			"project_id": "proj-abc",
		})
		want := "Added task 55 to release v1.0 in project proj-abc."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("empty vars map returns template as-is", func(t *testing.T) {
		got := resolver.Resolve("task.create", map[string]string{})
		want := "Task created. Next: claim it with tasks action=claim task_id={task_id}."
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("nil hints map returns empty string", func(t *testing.T) {
		nilResolver := NewHintResolver(nil)
		got := nilResolver.Resolve("task.create", map[string]string{"task_id": "1"})
		if got != "" {
			t.Errorf("expected empty string for nil hints, got %q", got)
		}
	})
}
