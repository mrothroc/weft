package daemonproto

import public "wefthq.dev/weft/core/plugin/daemonproto"

const (
	RedispatchClaimant            = public.RedispatchClaimant
	MethodTaskReopenForRedispatch = public.MethodTaskReopenForRedispatch
	MethodTaskRestoreEscalated    = public.MethodTaskRestoreEscalated
)

var DecodeRetiredDispatchParams = public.DecodeRetiredDispatchParams
var RetiredDispatchMutation = public.RetiredDispatchMutation
