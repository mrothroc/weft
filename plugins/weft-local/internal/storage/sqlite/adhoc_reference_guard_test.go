package sqlite

import (
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestAdhocReferenceGuardCrossLease(t *testing.T) {
	s, prior, _ := adhocGuardHelperFixture(t)
	i := conformancetest.NewAdhocIssuer(t)
	err := s.WithTx(t.Context(), func(tx storage.Store) error {
		id, e := AdhocStoreID(t.Context(), tx)
		if e != nil {
			return e
		}
		scope, e := AdhocTaskScope(t.Context(), tx, daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: id, ProviderPartition: "partition", SourceRoot: prior.Intent.Authority.SourceRoot}, prior.Intent.Authority.TaskRef)
		if e != nil {
			return e
		}
		p := i.Sign(t, i.Operation(scope, "reserve", "reserve"))
		if e = ReserveAdhocReferenceGuard(t.Context(), tx, p); e != nil {
			return e
		}
		if _, e = RequireAdhocReferenceGuard(t.Context(), tx, p); e != nil {
			return e
		}
		op := i.Operation(scope, "activate", "activate")
		op.LeaseGeneration = "2"
		if _, e = RequireAdhocReferenceGuard(t.Context(), tx, i.Sign(t, op)); e == nil {
			t.Fatal("different lease matched reservation")
		}
		var bearer, locator string
		q, e := completionSQL(tx)
		if e != nil {
			return e
		}
		if e = q.QueryRowContext(t.Context(), `SELECT lease_token,authority_locator FROM adhoc_task_guards WHERE binding_id=?`, p.Operation.BindingID).Scan(&bearer, &locator); e != nil {
			return e
		}
		if bearer != "" || locator != "" {
			t.Fatal("v2 guard retained host bearer/locator")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
