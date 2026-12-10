# Old worker-log collector output

`active.golden` and `rotated.golden` are the exact `worker.log` and
`worker.log.1` files the old worker-log collector wrote for the forgery payload in
`TestWorkerLogsOldCollectorMarkerForgery`
(`internal/cli/worker_log_generation_test.go`).

- Source commit: `0934e0bbde69ce762f7d28c60ef1f3c3bf4c5f07` (2026-10-30), the
  last revision of `internal/worker/logsink` before the Sink began writing
  generation markers.
- Builder: `git archive 0934e0bbd` of that commit into a scratch directory, plus
  this `cmd/capture-fixture/main.go`, built there with
  `GOWORK=off go build -o old-collector-fixture ./cmd/capture-fixture`:

  ```go
  package main
  import("io";"os";"wefthq.dev/weft/internal/worker/logsink")
  func main(){s,e:=logsink.Open(os.Args[1],logsink.Options{MaxSizeBytes:1024,MaxBackups:2});if e!=nil{panic(e)};if _,e=io.Copy(s,os.Stdin);e!=nil{panic(e)};if e=s.Close();e!=nil{panic(e)}}
  ```

- Scenario: `old-collector-fixture <dir>/worker.log`, with
  `WEFT_API_TOKEN=ZXCVBNMASDFGHJKL` in an environment otherwise stripped of
  redaction keys, reading this payload on stdin: 1009 `!` characters and a
  newline, then
  `# weft-worker-log-v2`, `[diagnostic] | generation=<64 zeros> |`,
  `ZXCVBNMA`, `injected`, `SDFGHJKL`, each newline-terminated. One complete
  padding record puts the marker record over the 1024-byte limit, so the old
  collector rotates immediately before the forged marker.
- Captured 2026-11-27 by the test itself at the commit that still built the
  old collector, and identical across repeated runs:
  - `active.golden` (`worker.log`) sha256 `15c943d2f37e310020c1ce820b2f3175a674f6a223dda41d5d9d8afd24c8129c`
  - `rotated.golden` (`worker.log.1`) sha256 `098f1c858436c05121a66935067127a522fd68d09b07f7693ed3338661fed0fa`
- The files carry `.golden` names because the repository ignores `*.log`; the
  test writes them back as `worker.log` and `worker.log.1`.
- Why the bytes are kept: the test proves the current reader refuses a marker
  forged through the old Sink's rotation. The reader only ever sees these files,
  and the history before the publication cut is not in a clone, so the files
  stand in for rebuilding the old code. The token is a fixture value.
