//go:build darwin || linux

package adhoclease_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestMaintenanceQuiescenceLayoutAndDrainCases(t *testing.T) {
	for _, name := range []string{"pre-enrollment", "missing-file", "absent-owner", "partial-object", "partial", "missing-index", "version", "missing-enrollment", "provenance", "bindings", "pending", "uncertain", "unknown", "invalid-receipt", "missing-receipt", "nonce"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			reason := ""
			switch name {
			case "pre-enrollment":
				pre := newUnopenedFixture(t)
				observeClear(t, pre)
				if _, err := os.Stat(pre.config.IssuerDirectory); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("observation created issuer directory", err)
				}
				return
			case "missing-file":
				f.config.Path = filepath.Join(t.TempDir(), "missing.db")
				reason = "owner_absent"
			case "absent-owner":
				f.config.Path = filepath.Join(t.TempDir(), "empty.db")
				db, err := sql.Open("sqlite", f.config.Path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = db.Exec("CREATE TABLE foreign_owner(id TEXT)"); err != nil {
					t.Fatal(err)
				}
				_ = db.Close()
				reason = "owner_absent"
			case "partial-object":
				f.config.Path = filepath.Join(t.TempDir(), "partial.db")
				db, err := sql.Open("sqlite", f.config.Path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = db.Exec("CREATE VIEW adhoc_fragment AS SELECT 1"); err != nil {
					t.Fatal(err)
				}
				_ = db.Close()
				reason = "enrollment_unresolved"
			case "partial":
				_, _ = f.db.Exec("DROP TABLE adhoc_operations")
				reason = "enrollment_unresolved"
			case "missing-index":
				_, _ = f.db.Exec("DROP INDEX adhoc_one_current_issuer")
				reason = "enrollment_unresolved"
			case "version":
				_, _ = f.db.Exec("UPDATE _dispatch_admission_meta SET value='unknown' WHERE key='schema_version'")
				reason = "enrollment_unresolved"
			case "missing-enrollment":
				_, _ = f.db.Exec("DELETE FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'")
				reason = "enrollment_unresolved"
			case "provenance":
				_, _ = f.db.Exec("DELETE FROM _dispatch_admission_meta WHERE key='attachment_provenance'")
				reason = "witness_unresolved"
			default:
				g := f.grant(t)
				switch name {
				case "bindings":
					_, err := f.db.Exec(`INSERT INTO adhoc_task_bindings(binding_id,lease_token,plugin_owner,plugin_store_id,task_ref,actor_id,phase) VALUES('binding',?,'owner','store','task','actor','requested')`, g.Run.Lease.Token)
					if err != nil {
						t.Fatal(err)
					}
					if err := f.store.Fence(t.Context(), g); err != nil {
						t.Fatal(err)
					}
					reason = "bindings_active"
				case "pending", "uncertain":
					if err := f.store.Fence(t.Context(), g); err != nil {
						t.Fatal(err)
					}
					_, err := f.db.Exec(`INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at) VALUES('operation',?,?,?,?,'probe','digest','{}',?,'stamp')`, g.Run.Lease.Token, g.Run.RunID, g.Run.Attempt, g.Run.Lease.Generation, name)
					if err != nil {
						t.Fatal(err)
					}
					reason = "effects_unresolved"
				default:
					observer := f.store.NewProcessObserver(g)
					ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
					if err := observer.BeforeStart(ctx, "launch"); err != nil {
						t.Fatal(err)
					}
					if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: "launch", Joined: true}); err != nil {
						t.Fatal(err)
					}
					if err := f.store.Fence(ctx, g); err != nil {
						t.Fatal(err)
					}
					reason = "drain_unproven"
					if name != "unknown" {
						var receipt any = []byte(`{}`)
						if name == "missing-receipt" {
							receipt = nil
						}
						if name == "nonce" {
							receipt, _ = json.Marshal(execproc.ProcessEvidence{Nonce: "wrong", NotStarted: true})
						}
						if _, err := f.db.Exec("UPDATE adhoc_execution_drains SET phase='drained',drain_receipt=?", receipt); err != nil {
							t.Fatal(err)
						}
						reason = "drain_invalid"
					}
				}
			}
			before := delegateMetadata(t, f)
			filesBefore := quiescenceAuthorityFiles(t, f.config.IssuerDirectory)
			called := false
			err := adhoclease.WithMaintenanceQuiescence(t.Context(), f.config, func(adhoclease.MaintenanceQuiescence) error { called = true; return nil })
			quiescenceReason(t, err, reason)
			if called {
				t.Fatal("refusal certified")
			}
			if !reflect.DeepEqual(filesBefore, quiescenceAuthorityFiles(t, f.config.IssuerDirectory)) {
				t.Fatal("refusal changed authority files")
			}
			if after := delegateMetadata(t, f); after != before {
				t.Fatal("refusal changed source")
			}
			if name == "missing-file" {
				if _, err := os.Stat(f.config.Path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("missing source created", err)
				}
			}
		})
	}
}
func TestMaintenanceQuiescenceWitnessCases(t *testing.T) {
	for _, name := range []string{"missing", "corrupt", "oversized", "version", "enrolling", "prepared", "prepared-native", "head", "permissions", "anchor", "directory"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.config.IssuerDirectory, "witness.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var record map[string]json.RawMessage
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "missing":
				err = os.Remove(path)
			case "corrupt":
				err = os.WriteFile(path, []byte(`{`), 0600)
			case "oversized":
				err = os.WriteFile(path, bytes.Repeat([]byte("x"), 128*1024), 0600)
			case "version":
				record["version"] = []byte("99")
			case "enrolling":
				record["state"] = []byte(`"enrolling"`)
			case "prepared":
				record["state"] = []byte(`"prepared"`)
			case "prepared-native":
				err = adhoclease.LeaveMaintenancePreparedForTest(t.Context(), f.store)
			case "head":
				_, err = f.db.Exec(`UPDATE adhoc_continuity SET head='{}'`)
			case "permissions":
				err = os.Chmod(path, 0644)
			case "anchor":
				err = os.Remove(filepath.Join(f.config.IssuerDirectory, "continuity.lock.anchor"))
			case "directory":
				err = os.Chmod(f.config.IssuerDirectory, 0755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if name == "version" || name == "enrolling" || name == "prepared" {
				raw, err = json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(path)
			filesBefore := quiescenceAuthorityFiles(t, f.config.IssuerDirectory)
			source := delegateMetadata(t, f)
			called := false
			err = adhoclease.WithMaintenanceQuiescence(t.Context(), f.config, func(adhoclease.MaintenanceQuiescence) error { called = true; return nil })
			quiescenceReason(t, err, "witness_unresolved")
			after, _ := os.ReadFile(path)
			if !reflect.DeepEqual(filesBefore, quiescenceAuthorityFiles(t, f.config.IssuerDirectory)) {
				t.Fatal("witness refusal changed authority files")
			}
			if called || !bytes.Equal(before, after) || delegateMetadata(t, f) != source {
				t.Fatal("inspection repaired or certified bad witness")
			}
		})
	}
}
func TestMaintenanceQuiescenceReadOnlyAndContinuation(t *testing.T) {
	f := newFixture(t)
	before := delegateMetadata(t, f)
	path := filepath.Join(f.config.IssuerDirectory, "witness.json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	filesBefore := quiescenceAuthorityFiles(t, f.config.IssuerDirectory)
	sentinel := errors.New("continuation stopped")
	var snapshot *sql.Tx
	err = adhoclease.ObserveMaintenanceForTest(t.Context(), f.config, func(adhoclease.MaintenanceQuiescence) error {
		if snapshot == nil {
			return errors.New("missing real snapshot")
		}
		var value int
		if err := snapshot.QueryRow("SELECT 1").Scan(&value); !errors.Is(err, sql.ErrTxDone) {
			_ = snapshot.Rollback()
			return errors.New("snapshot still open during handoff")
		}
		return sentinel
	}, func(db *sql.DB) {
		if _, err := db.Exec("UPDATE adhoc_run_epochs SET attempt_counter=attempt_counter+1"); err == nil {
			t.Fatal("query-only handle accepted a write")
		}
	}, func(tx *sql.Tx) { snapshot = tx }, nil)
	if err != sentinel {
		t.Fatal("continuation error changed", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(filesBefore, quiescenceAuthorityFiles(t, f.config.IssuerDirectory)) {
		t.Fatal("read changed authority files")
	}
	if !bytes.Equal(original, after) || delegateMetadata(t, f) != before {
		t.Fatal("read changed native evidence")
	}
}

// Snapshot private-key metadata only; observation must never read key material.
func quiescenceAuthorityFiles(t *testing.T, root string) map[string]struct {
	Mode             fs.FileMode
	Size             int64
	Modified         time.Time
	Identity, Digest string
} {
	t.Helper()
	out := map[string]struct {
		Mode             fs.FileMode
		Size             int64
		Modified         time.Time
		Identity, Digest string
	}{}
	directory, err := os.OpenRoot(root)
	if errors.Is(err, os.ErrNotExist) {
		return out
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	}()
	err = fs.WalkDir(directory.FS(), ".", func(relative string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := directory.Lstat(relative)
		if err != nil {
			return err
		}
		identity, digest := "", ""
		if info.Mode().IsRegular() {
			// Preserve FileIdentity's device/inode representation using metadata from
			// the anchored root, without resolving an absolute path a second time.
			native, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return sqliteguard.ErrSourceIdentityUnsupported
			}
			identity = fmt.Sprintf("file:%x:%x", native.Dev, native.Ino)
			if entry.Name() == "witness.json" {
				raw, err := directory.ReadFile(relative)
				if err != nil {
					return err
				}
				digest = daemonproto.MaintenanceBytesDigest(raw)
			}
		}
		out[relative] = struct {
			Mode             fs.FileMode
			Size             int64
			Modified         time.Time
			Identity, Digest string
		}{info.Mode(), info.Size(), info.ModTime(), identity, digest}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
