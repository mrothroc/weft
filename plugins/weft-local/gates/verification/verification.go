package verification

import internalverification "wefthq.dev/weft/plugins/weft-local/internal/gates/verification"

type VerificationInput = internalverification.VerificationInput
type BuildTestGate = internalverification.BuildTestGate

type Evaluation = internalverification.Evaluation
type Policy = internalverification.Policy
type PolicyBindingError = internalverification.PolicyBindingError
type Receipt = internalverification.Receipt

var ErrNotApplicable = internalverification.ErrNotApplicable
var LoadBoundPolicy = internalverification.LoadBoundPolicy
var DecodeReceipt = internalverification.DecodeReceipt
