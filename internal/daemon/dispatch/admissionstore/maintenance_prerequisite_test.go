package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"modernc.org/sqlite"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/sqliteguard"
)

type maintenancePrerequisite interface {
	maintenancePrerequisite(context.Context) (bool, error)
}

func TestAdmissionMaintenanceAtomicPrerequisite(t *testing.T) {
	s, r, history, esc, epoch := acceptedResolutionFixture(t)
	port, ok := any(s).(maintenancePrerequisite)
	if !ok {
		t.Fatal("read-only prerequisite classifier missing")
	}
	clear, e := port.maintenancePrerequisite(t.Context())
	if e != nil || !clear {
		t.Fatal("clear accepted occurrence", clear, e)
	}
	effect, _, e := s.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "answer", "daemon:redispatch")
	if e != nil {
		t.Fatal(e)
	}
	clear, e = port.maintenancePrerequisite(t.Context())
	if e != nil || clear {
		t.Fatal("outstanding atomic intent not blocked", clear, e)
	}
	if effect.State != "intent" {
		t.Fatal("fixture did not create an original atomic intent", effect)
	}
	if _, e = history.ResolveEscalationAndAcknowledge(t.Context(), esc.ID, "answer", "daemon:redispatch", func(ctx context.Context, tx *sql.Tx) error {
		return s.AckEffectInTx(ctx, tx, r, epoch, effect.ID, effect.Digest)
	}); e != nil {
		t.Fatal(e)
	}
	clear, e = port.maintenancePrerequisite(t.Context())
	if e != nil || !clear {
		t.Fatal("genuine original acknowledgment blocked", clear, e)
	}
}

func TestMaintenanceAtomicPrerequisiteWriterHandoff(t *testing.T) {
	s, r, history, esc, epoch := acceptedResolutionFixture(t)
	reservation, e := history.MigrationOwner().Reserve(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := reservation.Close(); e != nil {
			t.Error(e)
		}
	}()
	clear, e := s.maintenancePrerequisite(t.Context())
	if e != nil || !clear {
		t.Fatal("fresh prerequisite", clear, e)
	}
	// The actual admission writer must not win after the final read while the
	// history owner retains the shared-file reservation. Its native busy result
	// proves attempted writer acquisition; merely launching a goroutine does not.
	effect, _, e := s.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "answer", "daemon:redispatch")
	if e == nil {
		t.Fatal("atomic intent committed in the prerequisite-to-fence window", effect)
	}
	var busy *sqlite.Error
	if !errors.As(e, &busy) || busy.Code()&255 != 5 {
		t.Fatal("writer did not reach native lock contention", e)
	}
	maps := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: filepath.Dir(s.path), ProviderNamespace: "owner", RepoRoot: filepath.Dir(s.path)}}
	md, e := sqliteguard.MappingDigest(maps)
	if e != nil {
		t.Fatal(e)
	}
	plan := sqliteguard.Plan{ID: "maintenance-session", SourceFingerprint: strings.Repeat("a", 64), MappingDigest: md, ProviderNamespace: "owner", RepoRoot: filepath.Dir(s.path), Mappings: maps}
	if _, e = reservation.Begin(t.Context(), plan); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "answer", "daemon:redispatch"); e == nil {
		t.Fatal("atomic intent committed after durable fence")
	}
	var blocked *sqliteguard.MaintenanceError
	if !errors.As(e, &blocked) || blocked.SessionID != "maintenance-session" {
		t.Fatal("missing typed durable refusal", e)
	}
	clear, e = s.maintenancePrerequisite(t.Context())
	if e != nil || !clear {
		t.Fatal("late writer changed source", clear, e)
	}
}
