package adhoclease_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestM0EnrollmentPreparationHandoffPreservesOwner(t *testing.T) {
	for _, change := range []string{"none", "operator", "source", "issuer"} {
		t.Run(change, func(t *testing.T) {
			f := newUnopenedFixture(t, true)
			interrupted := errors.New("configuration handoff ended")
			err := adhoclease.WithEnrollmentPreparation(t.Context(), f.config, nil, func(context.Context) error { return interrupted })
			if !errors.Is(err, interrupted) {
				t.Fatal(err)
			}
			var original []byte
			if err = f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&original); err != nil {
				t.Fatal(err)
			}
			if change != "none" {
				var record map[string]any
				if err = json.Unmarshal(original, &record); err != nil {
					t.Fatal(err)
				}
				switch change {
				case "operator":
					record["operator_id"] = strconv.Itoa(os.Geteuid() + 1)
				case "source":
					record["attachment_digest"] = "foreign-source"
				case "issuer":
					record["issuer_id"] = "foreign-issuer"
				}
				original, err = json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = f.db.Exec(`UPDATE _dispatch_admission_meta SET value=? WHERE key='adhoc_enrollment'`, original); err != nil {
					t.Fatal(err)
				}
			}
			before := delegateMetadata(t, f)
			called := false
			err = adhoclease.WithEnrollmentPreparation(t.Context(), f.config, nil, func(scoped context.Context) error {
				called = true
				// The pending receipt is still not a completed enrollment, even
				// while its actual owner is allowed to resume the cutover.
				observed := false
				if e := adhoclease.WithMaintenanceQuiescence(scoped, f.config, func(adhoclease.MaintenanceQuiescence) error { observed = true; return nil }); e == nil || observed {
					t.Fatal("pending enrollment certified clear", e)
				}
				_, e := adhoclease.EnrollIssuer(scoped, f.config, false)
				return e
			})
			if change == "none" {
				if err != nil || !called {
					t.Fatal("original owner could not finish handoff", called, err)
				}
				var retained []byte
				if err = f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&retained); err != nil || string(retained) != string(original) {
					t.Fatal("original receipt replaced", err)
				}
			} else {
				if err == nil || called {
					t.Fatal("unproven owner resumed", called, err)
				}
				if after := delegateMetadata(t, f); after != before {
					t.Fatal("refusal changed source metadata")
				}
				if _, err = os.Lstat(f.config.IssuerDirectory); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("refusal created issuer directory", err)
				}
			}
		})
	}
}
