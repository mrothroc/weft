# Outside-decision wire vectors

These are literal codec/digest fixtures, not authority credentials or evidence of
scheduler/provider integration. Ordinary and converted-origin executions use the
same admitted worker arm. No scheduler authorization arm is supported.

Each of the seven methods has a request and response pair. `worker.json` pins the
private worker authority shape; `digest_vectors.json` pins the bearer-free source,
full selected RunEvent, publication request preimage and publication receipt.
Canonical encoding uses DispatchRequestDigest (sorted keys, retained numbers,
UTF-8 with the existing JSON escaping profile). Existing settlement vectors are
unchanged. The lease fingerprint vector is pinned separately in the codec test.

The new wire markers, method literals and all declared/emitted keys are pinned
by the public wire tests. Changing these vectors requires a contract decision.
Native boundary suites must acquire genuine admitted identities and grants and
obtain real coherent context tokens; copying these literals cannot certify them.
