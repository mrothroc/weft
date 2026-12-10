package storage

import (
	"context"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// DecisionRecord preserves full owner data and immutable origin coordinates.
// Source is absent only for legacy/interchange records, never invented.
type DecisionRecord struct {
	ProviderNamespace string                             `json:"provider_namespace"`
	RepoRoot          string                             `json:"repo_root"`
	Decision          daemonproto.OutsideDecisionView    `json:"decision"`
	Source            *daemonproto.OutsideDecisionSource `json:"source"`
}

// DecisionRepository is available only on the caller's transaction store.
// It provides persistence, not live task mutation or publication authority.
// The later owner use case must join task policy/audit, claims and receipts in
// this transaction; none of these methods advertises or activates that use case.
type DecisionRepository interface {
	CreateTaskDecision(context.Context, DecisionRecord) error
	ReadTaskDecision(context.Context, string) (DecisionRecord, error)
	ReplaceTaskDecision(context.Context, string, DecisionRecord) error
	PutDecisionPublication(context.Context, daemonproto.OutsideDecisionPublicationReceipt) error
	ReadDecisionPublication(context.Context, string, string) (daemonproto.OutsideDecisionPublicationReceipt, error)
	PutDecisionSettlement(context.Context, daemonproto.DispatchSettlementReceipt) error
	ReadDecisionSettlement(context.Context, daemonproto.DispatchLifecycleBinding, string) (daemonproto.DispatchSettlementReceipt, error)
}

// DecisionContextReader serves task and decision facts from one owner snapshot.
// Only explicit inactive composition implements it until the ownership cutover.
type DecisionContextReader interface {
	Context(context.Context, daemonproto.OutsideDecisionContextParams) (daemonproto.OutsideDecisionContextResult, error)
}

// DecisionSelectionWriter requires a captured, authenticated lease context.
// It checks the actual acquisition under its existing native writer transaction.
type DecisionSelectionWriter interface {
	AuthorizeDecisionSelection(context.Context, Store, daemonproto.OutsideDecisionSelectionAuthorizeParams) (daemonproto.OutsideDecisionSelectionAuthorizeResult, error)
}

// DecisionHistoryAuthorizer is an independent current audit/recovery principal
// supplied by trusted composition. Receipt IDs and expired tokens are not read
// credentials. This port must succeed before any historical database read.
type DecisionHistoryAuthorizer interface {
	AuthorizeDecisionHistory(context.Context, daemonproto.OutsideDecisionSource) error
}

type DecisionSelectionReader interface {
	ReadDecisionSelection(context.Context, daemonproto.OutsideDecisionSelectionReadParams, DecisionHistoryAuthorizer) (daemonproto.OutsideDecisionSelectionReadResult, error)
}
