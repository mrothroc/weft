package gate

import coreresult "wefthq.dev/weft/core/result"

// resultEnvelopeContract keeps the gate package compiled against the
// canonical transport envelope while GateResult remains the in-process check
// result used by Gate.Check.
var _ = coreresult.Result{}
