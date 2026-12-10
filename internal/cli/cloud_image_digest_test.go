package cli

import "testing"

func TestCloudImageDigestFromEnv(t *testing.T) {
	t.Run("IMAGE_DIGEST takes precedence over K_REVISION", func(t *testing.T) {
		t.Setenv("IMAGE_DIGEST", "sha256:primary")
		t.Setenv("K_REVISION", "sha256:fallback")
		got := CloudImageDigestFromEnv()
		if got != "sha256:primary" {
			t.Errorf("got %q, want %q", got, "sha256:primary")
		}
	})

	t.Run("K_REVISION fallback when IMAGE_DIGEST is empty", func(t *testing.T) {
		t.Setenv("IMAGE_DIGEST", "")
		t.Setenv("K_REVISION", "sha256:fallback")
		got := CloudImageDigestFromEnv()
		if got != "sha256:fallback" {
			t.Errorf("got %q, want %q", got, "sha256:fallback")
		}
	})

	t.Run("empty when neither is set", func(t *testing.T) {
		t.Setenv("IMAGE_DIGEST", "")
		t.Setenv("K_REVISION", "")
		got := CloudImageDigestFromEnv()
		if got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
}
