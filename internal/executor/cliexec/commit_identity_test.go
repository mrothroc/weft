package cliexec

import (
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/config"
)

func TestManagedCommitIdentityOverlay(t *testing.T) {
	root := repositoryFixture(t)
	id, err := config.ParseCommitIdentity("Release Team <team@example.invalid>")
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRunCommitIdentity(t.Context(), id)
	ctx = WithManagedLaunchGit(ctx, &executor.ManagedWorkspaceGit{RootDir: root})
	inv := Invocation{Dir: root, EnvAllowlist: []string{"PATH", "GIT_AUTHOR_DATE"}}
	base := append(os.Environ(), "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z")
	want := map[string]string{"GIT_AUTHOR_NAME": id.Name(), "GIT_COMMITTER_NAME": id.Name(), "GIT_AUTHOR_EMAIL": id.Email(), "GIT_COMMITTER_EMAIL": id.Email()}
	for key := range want {
		inv.EnvAllowlist = append(inv.EnvAllowlist, key)
		base = append(base, key+"=ambient-"+key)
	}
	env, err := prepareLaunchEnv(ctx, inv, base)
	if err != nil {
		t.Fatal(err)
	}
	values := envMap(env)
	for key, value := range want {
		count := 0
		for _, entry := range env {
			if strings.HasPrefix(entry, key+"=") {
				count++
			}
		}
		if count != 1 || values[key] != value {
			t.Fatalf("%s count=%d value=%q", key, count, values[key])
		}
	}
	if values["GIT_AUTHOR_DATE"] != "2000-01-01T00:00:00Z" || values["GIT_CONFIG_COUNT"] == "" {
		t.Fatal("lost date or Git guard")
	}
	child, err := prepareLaunchEnv(WithManagedLaunchGit(ctx, nil), inv, base)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := ProbeEnv(base, "", inv.EnvAllowlist)
	if err != nil {
		t.Fatal(err)
	}
	for key := range want {
		if envMap(child)[key] != "ambient-"+key || envMap(probe)[key] != "ambient-"+key {
			t.Fatalf("managed identity escaped to unmanaged launch or probe: %s", key)
		}
	}
	if _, err := managedCommitEnv(ctx, Invocation{Dir: root + "-other"}); err == nil {
		t.Fatal("accepted a different workspace")
	}
	if _, err := managedCommitEnv(WithRunCommitIdentity(ctx, config.CommitIdentity{}), inv); err == nil {
		t.Fatal("accepted empty identity binding")
	}
	inv.EnvAllowlist = []string{}
	if _, err := prepareLaunchEnv(ctx, inv, base); err == nil {
		t.Fatal("managed launch accepted an empty environment")
	}
}
