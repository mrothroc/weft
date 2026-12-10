This directory holds deterministic code-review parity fixtures shared with
external plugin tests.

`aws_secret.go.txt` intentionally contains the synthetic AWS access key
`AKIA0123456789ABCDEF`. It is not a real credential. Keep the `.txt` suffix so
test fixtures are not treated as Go test sources while still exercising
StaticGate's raw content scanner.
