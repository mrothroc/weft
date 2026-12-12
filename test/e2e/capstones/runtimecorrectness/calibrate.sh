#!/bin/sh
# Collect Runtime correctness I capstone CPU calibration samples on the
# calibrated Linux host class.
#
# This is a calibration JOB, not a gate: it runs the complete capstone in
# calibration mode N times and prints one intentional nonzero sample per run.
# Admission of a new hardware class requires these samples, a doubled-work
# replay, and a reviewed entry in rcCPUCalibrations (test/e2e/capstones/
# runtimecorrectness/rc_capstone_test.go). Hosts outside the admitted classes
# run the verdicts and report "AH AFFORDABILITY SKIPPED" instead of enforcing
# an invented budget. Rerun this job on every admitted class after a toolchain
# pin change.
#
# Run from a clean disposable checkout with the repository toolchain staged
# (make build). Do not set HOME, GOPATH, GOCACHE or GOMODCACHE yourself; the
# isolation runner pins the real Go/Git caches and moves only HOME.
#
#   test/e2e/capstones/runtimecorrectness/calibrate.sh
#
# Tunables:
#   RC_SAMPLES   number of sequential samples (default 3)
#   RC_PKG       capstone package (default ./test/e2e/capstones/runtimecorrectness/)
#
# Each sample prints a line of the form
#   RC CPU CALIBRATION SAMPLE (intentional nonzero): <host> compiler=<go> cpu_ns=<n> wall=<d> GOMAXPROCS=<n>
# alongside the failing test result the calibration mode intentionally reports.
set -eu
samples=${RC_SAMPLES:-3}
pkg=${RC_PKG:-./test/e2e/capstones/runtimecorrectness/}
repo=$(CDPATH='' cd "$(dirname "$0")/../../../.." && pwd)
cd "$repo"

case "$samples" in ''|*[!0-9]*|0) echo "RC_SAMPLES must be a positive integer" >&2; exit 2 ;; esac

# The calibration host must be Linux; the admitted class is defined by its
# /proc/cpuinfo identity and compiler.
if [ "$(uname -s)" != "Linux" ]; then
	echo "calibrate.sh: run on the calibrated Linux host class (uname=$(uname -s))" >&2
	exit 2
fi

unset WEFT_RUNTIME_DIR WEFT_CAPSTONE_BINARY WEFT_E2E_HOST_MANIFEST
scratch=${TMPDIR:-/tmp}/rc-calibrate.noindex
mkdir -p "$scratch"

for i in $(seq 1 "$samples"); do
	echo "=== RC calibration sample $i/$samples ==="
	# A fresh per-run HOME per sample, watched by the isolation checker. The
	# intentional failure is the sample; keep going so every sample prints.
	WEFT_RC_CPU_CALIBRATE=1 sh tools/check-cpu-budget/run \
		python3 tools/check-runtime-isolation/run-isolated "$scratch/home-$i" \
		go test -count=1 -p 1 -parallel 1 -timeout 30m \
		-run '^TestRCCapstone$' -v "$pkg" || true
done

echo
echo "Record the three RC CPU CALIBRATION SAMPLE lines (cpu_ns, wall, start load,"
echo "host identity, compiler and source revision) on the release task, then derive"
echo "the limit with e2ehost.CPUCalibration.Limit before admitting the class."
