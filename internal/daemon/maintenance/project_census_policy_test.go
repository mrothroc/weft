package maintenance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensus"

	"wefthq.dev/weft/internal/procidentity"
)

type policyExecutableSet map[string]bool

func (p policyExecutableSet) Matches(_ context.Context, path string) (bool, error) {
	data, err := os.ReadFile(path)
	sum := sha256.Sum256(data)
	return p[hex.EncodeToString(sum[:])], err
}
func censusPolicyFixture(t *testing.T) (ProjectCensusRequest, procidentity.IndependentTable, string, string) {
	t.Helper()
	r, table := projectCensusFixture()
	host, shell := filepath.Join(t.TempDir(), "host-image"), filepath.Join(t.TempDir(), "shell-image")
	for path, body := range map[string]string{host: "host content", shell: "different interpreter content"} {
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	r.Coordinator.Identity.Exe = host
	table.Processes[0] = r.Coordinator
	sum := sha256.Sum256([]byte("host content"))
	r.Executables = policyExecutableSet{hex.EncodeToString(sum[:]): true}
	return r, table, host, shell
}
func TestM0CensusUnboundShellForeign(t *testing.T) {
	r, table, _, shell := censusPolicyFixture(t)
	row := projectLiveRow()
	row.Identity.Exe = shell
	table.Processes = append(table.Processes, row)
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal("readable non-matching executable is foreign", err)
	}
}
func TestM0CensusOtherUIDForeign(t *testing.T) {
	for _, retained := range []bool{false, true} {
		r, table, host, _ := censusPolicyFixture(t)
		row := projectLiveRow()
		row.Identity.Exe = ""
		row.UID = 1
		row.ReadError = procidentity.ErrProcessArgsUnavailable
		table.Processes = append(table.Processes, row)
		if retained {
			launch := projectLaunch(row, r.Host, r.SourceIdentity, "engine")
			launch.Executable = host
			r.Launches = []ProjectLaunch{launch}
		}
		if err := projectcensus.Classify(censusRequest(r), table); err != nil {
			t.Fatal("other OS user must be foreign before executable binding", err)
		}
	}
}
func TestM0CensusSameUIDUnreadableRefuses(t *testing.T) {
	r, table, _, shell := censusPolicyFixture(t)
	row := projectLiveRow()
	row.Identity.Exe = shell
	row.ReadError = procidentity.ErrProcessArgsUnavailable
	table.Processes = append(table.Processes, row)
	requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
}
func TestM0CensusPositiveExecutableRefuses(t *testing.T) {
	for _, name := range []string{"host", "renamed-copy", "descendant"} {
		t.Run(name, func(t *testing.T) {
			r, table, host, shell := censusPolicyFixture(t)
			row := projectLiveRow()
			row.Identity.Exe = host
			if name == "renamed-copy" {
				data, err := os.ReadFile(host)
				if err != nil {
					t.Fatal(err)
				}
				directory := t.TempDir()
				root, err := os.OpenRoot(directory)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if e := root.Close(); e != nil {
						t.Error(e)
					}
				})
				row.Identity.Exe = filepath.Join(directory, "unrelated-name")
				if err = root.WriteFile("unrelated-name", data, 0700); err != nil {
					t.Fatal(err)
				}
			}
			table.Processes = append(table.Processes, row)
			if name == "descendant" {
				row.Identity.Exe = shell
				row.Process.ParentPID = r.Coordinator.Process.PID
				table.Processes[len(table.Processes)-1] = row
			}
			requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
		})
	}
}

func TestM0CensusOtherUserAncestorRefuses(t *testing.T) {
	for _, readErr := range []error{nil, procidentity.ErrProcessUnverifiable} {
		r, table, host, shell := censusPolicyFixture(t)
		parent := projectLiveRow()
		parent.Identity.Exe = host
		parent.UID = 1
		parent.ReadError = readErr
		child := parent
		child.Process.PID++
		child.Process.ParentPID = parent.Process.PID
		child.Identity.Exe = shell
		child.UID = 0
		child.ReadError = nil
		table.Processes = append(table.Processes, parent, child)
		requireProjectRefusal(t, projectcensus.Classify(censusRequest(r), table))
	}
}
