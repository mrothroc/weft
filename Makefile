.PHONY: check-build-toolchain check-build-toolchain-selftest build stage-bundled-binary test vet lint verify-golangci-lint-version verify-golangci-lint-config verify-golangci-lint-config-selftest install-golangci-lint lint-core-purity lint-core-purity-host-test-report lint-core-purity-host-test-selftest inventory-domain-imports lint-pending-purity lint-wire-payload-shape lint-wire-payload-shape-selftest lint-wire-payload-shape-name-selftest lint-wire-payload-shape-usage-selftest lint-wire-payload-shape-violation-selftest lint-wire-payload-shape-protocolerror-selftest lint-gofmt lint-gofmt-selftest verify-golangci-lint-version-selftest lint-file-length lint-file-length-selftest lint-docs-identifiers lint-docs-identifiers-selftest guard-old-history-selftest publication-cut-selftest lint-absolute-symlinks lint-absolute-symlinks-selftest lint-comment-id-leak lint-comment-id-leak-selftest lint-daemon-method-consts lint-daemon-method-consts-selftest lint-test-history lint-test-history-selftest lint-table-ownership lint-table-ownership-selftest lint-sql-offset lint-sql-offset-selftest lint-order-by-tiebreak lint-order-by-tiebreak-selftest lint-timefmt lint-timefmt-selftest lint-core-vocab lint-core-vocab-selftest lint-home-resolution lint-home-resolution-selftest lint-docs-vocab lint-docs-vocab-selftest lint-oss-product-refs lint-oss-product-refs-selftest lint-skill-topics lint-skill-topics-selftest lint-wire-detail-leak lint-wire-detail-leak-selftest parity-suite check check-impl check-modules check-lock-selftest go-work-modules-selftest verify-module-selfcontained verify-module-selfcontained-selftest clean install hooks generate generate-lifecycle generate-schemas generate-weft-process verify-generated stage-bundled-package stage-bundled-package-selftest verify-bundled-package verify-vendor test-v test-race test-cover test-e2e test-integration canary release-snapshot generate-sdlc-scoring generate-served-docs verify-generated-selftest verify-bundled-package-selftest lint-freshness-vocab lint-freshness-vocab-selftest test-effect-credential-hybrid

export MAKE_FOR_SHELL := $(MAKE)

# VERSION default must be a valid SemVer 2.0 string — the cloud plugin
# loader rejects non-semver values with `invalid semver "<val>"`. Fall back
# to "0.0.0-dev" (valid prerelease) when no root release tag is reachable.
VERSION ?= $(shell git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null || echo "0.0.0-dev")

# golangci-lint is version-sensitive: v2 requires version: "2" in the config
# (v1 configs break with "unsupported version" on v2 binaries). Pin the version
# here as the single source consumed by `make lint`, `make install-golangci-lint`
# and the pre-commit hook through print-golangci-lint-version. Keep the v prefix
# for go install. The binary is resolved through internal/scripts/golangci-lint-bin
# (the checksum-verified pinned install only; no PATH fallback) — see
# RESOLVE_GOLANGCI_LINT below. The module checksum for each pin is recorded in
# internal/scripts/golangci-lint.sum.
GOLANGCI_LINT_VERSION := v2.14.0

BUNDLED_PLUGIN_BINARY := internal/plugin/bundled/staged/weft-local/bin/weft-local

# stage-bundled-binary builds ONLY the bundled weft-local plugin binary into
# the staged tree at $(BUNDLED_PLUGIN_BINARY). That binary is GITIGNORED (only a
# committed *.placeholder lives in git) but is embedded into the host via
# `//go:embed staged ...` in internal/plugin/bundled/bundled.go. Since v10 P3 the
# host boots weft-local as a real stdio SUBPROCESS materialized from this embed
# tree; with only the placeholder present the host comes up with no SDLC/storage
# provider (TestCoreBootToolCount, the projects/storage e2e + integration tests
# all fail with "tool not found" / "no transport"). Any `go test` target that
# boots the host therefore depends on this target so the embed.FS contains the
# real binary at test-compile time — both locally and in CI (`make check` runs
# `make test`). The standalone `make parity-suite` entry point uses this same
# staging dependency.
# inventory.json is left alone:
# the runtime binary is intentionally exempt from inventory checks
# (internal/plugin/bundled/bundled_test.go) and special-cased in materialization.
stage-bundled-binary:
	@mkdir -p $(dir $(BUNDLED_PLUGIN_BINARY))
	CGO_ENABLED=0 sh internal/scripts/development-go-build "$(CURDIR)" -ldflags "-X main.Version=$(VERSION)" -o $(BUNDLED_PLUGIN_BINARY) ./cmd/weft-local

build: stage-bundled-binary
	@# Belt-and-braces: runtime source comparison also refuses a redirected revision.
	@set -eu; \
	for weft_git_key in $$(env | sed -n 's/^\(GIT_[A-Za-z0-9_]*\)=.*/\1/p'); do \
		unset "$$weft_git_key"; \
	done; \
	weft_revision=''; weft_modified=''; \
	if weft_revision=$$(git --no-optional-locks -C "$(CURDIR)" rev-parse --verify HEAD 2>/dev/null); then \
		weft_modified=unknown; \
		if weft_status=$$(git --no-optional-locks -C "$(CURDIR)" status --porcelain=v1 --untracked-files=normal --ignore-submodules=none 2>/dev/null); then \
			if [ -n "$$weft_status" ]; then weft_modified=true; else weft_modified=false; fi; \
		fi; \
	else \
		weft_revision=''; weft_modified=''; \
	fi; \
	set -x; \
	sh internal/scripts/development-go-build "$(CURDIR)" -ldflags "-X wefthq.dev/weft/internal/cli.Version=$(VERSION) -X wefthq.dev/weft/internal/mcp.developmentBuildRevision=$$weft_revision -X wefthq.dev/weft/internal/mcp.developmentBuildModified=$$weft_modified" -o weft ./cmd/weft
	CGO_ENABLED=0 sh internal/scripts/development-go-build "$(CURDIR)" -ldflags "-X main.Version=$(VERSION)" -o weft-local ./cmd/weft-local

INSTALL_DIR ?= $(HOME)/.local/bin

# install restages the bundled weft-local binary before installing the host.
# The host embeds internal/plugin/bundled/staged via `go:embed`, so a bare
# `make install` after a plugins/weft-local change would otherwise embed a
# stale plugin binary, and a fresh checkout may only have the placeholder.
# build stages that plugin and produces the single host artifact copied below.
# The Go build cache keeps the no-change case fast. install -d creates
# INSTALL_DIR first, since a fresh HOME has no ~/.local/bin. install depends
# only on build: installing a user binary must not change the clone's git
# config, and sandboxes that protect .git/config refuse that write. Contributors
# run `make hooks` themselves (CONTRIBUTING.md).
install: build
	@install -d "$(INSTALL_DIR)"
	@install weft "$(INSTALL_DIR)/weft"
	@echo "Installed weft $(VERSION) to $(INSTALL_DIR)/weft"

# hooks installs the version-controlled git hooks by pointing this clone's git
# at the committed .githooks/ directory (core.hooksPath). The git hooks are the
# fast LOCAL feedback layer (pre-commit + pre-push): they run the same quality
# and drift guards before code leaves your machine, complementing the GitHub
# Actions CI gate (.github/workflows/ci.yml runs `make check` on push/PR).
#
# This replaces the previously HAND-INSTALLED .git/hooks/pre-commit (which was
# not version-controlled and only existed on machines where someone copied it
# in). core.hooksPath is per-clone local git config (NOT committed), so a
# contributor's fresh clone runs `make hooks` once. Idempotent.
hooks:
	@git config core.hooksPath .githooks
	@echo "git hooks installed: core.hooksPath -> .githooks (pre-commit + pre-push)"

.PHONY: lint-m0-source-inventory refresh-m0-source-inventory verify-hook-m0-inventory-selftest
lint-m0-source-inventory:
	go test -trimpath -count=1 -run '^TestM0(Source|Inventory|ScannerSkipsGeneratedTableFiles$$)' ./internal/daemon/escalation/

# The test emits a candidate outside the checkout. Install it atomically only
# after the inventory and production coverage records both pass.
refresh-m0-source-inventory:
	@set -eu; \
	scratch="$$(mktemp -d)"; staged=; \
	trap 'rm -rf "$$scratch"; if [ -n "$$staged" ]; then rm -f "$$staged"; fi' EXIT; \
	reviewed=internal/daemon/escalation/testdata/m0-source-reviewed.json; \
	go test -trimpath -count=1 -run '^TestM0SourceCoverageInventory$$' ./internal/daemon/escalation/ \
		-args -update-m0-digests "$$scratch/reviewed.json" $(if $(filter 1,$(M0_ALLOW_BODY)),-m0-allow-body); \
	if ! cmp -s "$$scratch/reviewed.json" "$$reviewed"; then \
		staged="$$(mktemp "$$reviewed.XXXXXX")"; \
		cp "$$scratch/reviewed.json" "$$staged"; chmod 644 "$$staged"; \
		mv -f "$$staged" "$$reviewed"; \
	fi

verify-hook-m0-inventory-selftest:
	@internal/scripts/hook-m0-inventory-selftest

.PHONY: generate-m0-coverage-tables
generate-m0-coverage-tables:
	go run ./tools/gen-m0-coverage-tables -root .

generate: generate-m0-coverage-tables generate-tool-vocabulary generate-doc-regions generate-skill-descriptions generate-sdlc-scoring generate-lifecycle generate-schemas generate-served-docs generate-weft-process

.PHONY: generate-doc-regions verify-doc-regions verify-doc-regions-selftest
# Each operation builds local Go generator packages once. Outputs remain
# independent per registry entry; paranoid verification still executes twice.
generate-doc-regions:
	go run ./plugins/weft-local/internal/tools/docregions sync --build-go-generators

# PROOF TIER: B. The library's discrimination is proven at unit level
# (TestVerify_ReportsDriftWithoutWritingAndParanoidDetectsNondeterminism: hermetic
# fixture, mutates the generator source, asserts ExitPolicy + stale_region, asserts
# verify wrote nothing, reverts, asserts ExitCurrent). The CLI's flag-to-Options
# path and its exit-code mapping are proven by verify-doc-regions-selftest, which
# builds this entrypoint and asserts its rc and findings against synthetic
# deterministic, nondeterministic and empty-registry fixtures.
#
# --paranoid is required here: it runs every registered generator twice and
# rejects byte differences in consecutive runs, which is the ONLY automated check
# that catches a nondeterministic generator (a Go map iteration emits a different
# region body per run, so verify-generated then passes or fails depending on the
# run, and sync flips the region between forms indefinitely). Before this wiring
# nothing anywhere ran any generator twice. Boundary: byte-stability across two
# consecutive runs in ONE environment is not determinism across environments.
#
# The transition gate (plugins/weft-local/pluginserver/bridge_gate_registry.go,
# docsCurrentGate.Check) deliberately keeps the single-pass form: it runs on every
# in_progress -> verified transition, where a double-run is not worth the cost.
verify-doc-regions:
	go run ./plugins/weft-local/internal/tools/docregions verify --paranoid --build-go-generators

# verify-doc-regions-selftest proves the ENTRYPOINT discriminates, which the
# package unit tests cannot: they call the library, not the CLI make check runs.
# It builds the real CLI binary into a scratch dir (the package path only resolves
# from the repo, and the CLI takes its root from the working directory), then runs
# it with cwd set to each synthetic fixture and asserts rc AND the refusal code:
#   arm 1 deterministic fixture     -> rc 0, no findings (positive control)
#   arm 2 nondeterministic fixture  -> rc 1, nondeterministic_generator
#   arm 3 empty registry            -> rc 1, empty_generator_registry
# Arm 2 also fails if --paranoid is accepted but dropped: that generator is
# current on any single run, so only an honoured flag detects it.
#
# fixture() prepares each generated script OUTSIDE the timed run, for the same
# reason docregionstest.WriteGenerator does: the FIRST exec of a newly written
# executable pays a one-time OS check (macOS assesses provenance), and that cost
# must not land inside the 5s generator budget, where under load it surfaces as a
# bogus generator_timeout. Preparation execs the script once with
# WEFT_FIXTURE_PREPARE set, which the guard line turns into an immediate exit
# before the body; the marker it leaves proves the exec really reached the script.
# The docregions binary runs generators with a replaced environment, so the guard
# variable is never set during the run under test and the guarded line is inert.
verify-doc-regions-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_verify_doc_regions_selftest.XXXXXX")"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	if ! go build -o "$$scratchdir/docregions" ./plugins/weft-local/internal/tools/docregions; then \
		echo "ERROR: verify-doc-regions-selftest: failed to build the entrypoint."; \
		exit 1; \
	fi; \
	fixture() { \
		root="$$1"; genbody="$$2"; registry="$$3"; region="$$4"; \
		shebang='#!/bin/sh\n'; \
		case "$$genbody" in \
			"$$shebang"*) ;; \
			*) arm_fail "fixture generator must begin with a #!/bin/sh shebang: $$genbody";; \
		esac; \
		guard='[ -n "$${WEFT_FIXTURE_PREPARE:-}" ] && { : > "$$WEFT_FIXTURE_PREPARE"; exit 0; }\n'; \
		guarded="$$shebang$$guard$${genbody#"$$shebang"}"; \
		mkdir -p "$$root/docs" "$$root/tools" "$$root/.weft"; \
		env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$$root" init -q; \
		printf '# Doc\n\n<!-- weft:generated id=one -->\n%s\n<!-- /weft:generated id=one -->\n' "$$region" > "$$root/docs/a.md"; \
		printf '%b' "$$guarded" > "$$root/tools/gen.sh"; \
		chmod +x "$$root/tools/gen.sh"; \
		marker="$$scratchdir/prepare.marker"; rm -f "$$marker"; \
		if ! WEFT_FIXTURE_PREPARE="$$marker" "$$root/tools/gen.sh"; then \
			arm_fail "fixture prepare exec failed for $$root/tools/gen.sh"; \
		fi; \
		if [ ! -f "$$marker" ]; then \
			arm_fail "fixture prepare guard did not create $$marker: the guarded line is missing from the written script."; \
		fi; \
		rm -f "$$marker"; \
		printf '%b' "$$registry" > "$$root/.weft/doc-generators.yaml"; \
		env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$$root" add -- docs/a.md; \
	}; \
	arm_fail() { echo "ERROR: verify-doc-regions-selftest: $$1"; if [ -n "$$2" ]; then printf '%s\n' "$$2"; fi; exit 1; }; \
	det_gen='#!/bin/sh\nprintf "%s\n" "BODY"\n'; \
	nondet_gen='#!/bin/sh\nstate="$$(dirname "$$0")/.gen-state"\nif [ -f "$$state" ]; then rm -f "$$state"; printf "%s\n" "SECOND"; else : > "$$state"; printf "%s\n" "BODY"; fi\n'; \
	pinned_reg='version: 1\ngenerators:\n  one: {command: [tools/gen.sh], description: fixture, target: docs/a.md, timeout: 5s}\n'; \
	empty_reg='version: 1\ngenerators: {}\n'; \
	arm1="$$scratchdir/arm1"; fixture "$$arm1" "$$det_gen" "$$pinned_reg" 'BODY'; \
	out="$$(cd "$$arm1" && "$$scratchdir/docregions" verify --paranoid --build-go-generators 2>&1)"; rc=$$?; \
	if [ $$rc -ne 0 ]; then arm_fail "arm 1 (positive control): exit $$rc, want 0 on a deterministic generator." "$$out"; fi; \
	if printf '%s' "$$out" | grep -q 'nondeterministic_generator'; then arm_fail "arm 1: deterministic fixture reported nondeterminism." "$$out"; fi; \
	arm2="$$scratchdir/arm2"; fixture "$$arm2" "$$nondet_gen" "$$pinned_reg" 'BODY'; \
	out="$$(cd "$$arm2" && "$$scratchdir/docregions" verify --paranoid --build-go-generators 2>&1)"; rc=$$?; \
	if [ $$rc -ne 1 ]; then arm_fail "arm 2 (refusal): exit $$rc, want exactly 1 (0 means --paranoid was accepted but NOT honoured, or the comparison is missing)." "$$out"; fi; \
	if ! printf '%s' "$$out" | grep -q 'nondeterministic_generator'; then arm_fail "arm 2: refusal did not name the nondeterministic generator." "$$out"; fi; \
	arm3="$$scratchdir/arm3"; fixture "$$arm3" "$$det_gen" "$$empty_reg" 'BODY'; \
	printf '# Doc\n\nno generated regions\n' > "$$arm3/docs/a.md"; \
	env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$$arm3" add -- docs/a.md; \
	out="$$(cd "$$arm3" && "$$scratchdir/docregions" verify --paranoid --build-go-generators 2>&1)"; rc=$$?; \
	if [ $$rc -ne 1 ]; then arm_fail "arm 3 (degenerate registry): exit $$rc, want exactly 1; an empty double-run that exits 0 certifies nothing." "$$out"; fi; \
	if ! printf '%s' "$$out" | grep -q 'empty_generator_registry'; then arm_fail "arm 3: refusal did not name the empty registry cause." "$$out"; fi; \
	echo "verify-doc-regions-selftest: OK (arm 1 deterministic rc 0; arm 2 nondeterministic rc 1 naming nondeterministic_generator; arm 3 empty registry rc 1 naming empty_generator_registry)"

.PHONY: generate-gate-inventory
generate-gate-inventory:
	go run ./plugins/weft-local/internal/tools/gengateinventory

.PHONY: generate-skill-descriptions verify-skill-descriptions verify-skill-descriptions-selftest
# Local manifest generation remains owned by gengateinventory; the shared helper
# supplies its skill descriptions before this generator handles sibling manifests.
generate-skill-descriptions: generate-gate-inventory
	go run ./tools/gen-skill-descriptions --write --exclude-manifest plugins/weft-local/plugin.yaml

SKILL_DESCRIPTION_ROOT ?= .
SKILL_DESCRIPTION_BIN ?=
verify-skill-descriptions:
	@set -eu; checker='$(SKILL_DESCRIPTION_BIN)'; \
	if [ -z "$$checker" ]; then \
	  tmp="$$(mktemp -d)"; trap 'rm -rf "$$tmp"' EXIT; \
	  go build -o "$$tmp/checker" ./tools/gen-skill-descriptions; checker="$$tmp/checker"; \
	fi; \
	"$$checker" --check --root '$(SKILL_DESCRIPTION_ROOT)'

verify-skill-descriptions-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/gen-skill-descriptions

generate-served-docs:
	go generate ./internal/mcp/docs

# Weft uses a project-local workflow derived from the canonical SDLC lifecycle,
# with one repository-only addition: docs_current blocks in_progress -> verified.
generate-weft-process: generate-sdlc-scoring
	go run ./tools/gen-weft-process --out .weft/process.yaml

# Whole-file output registrations belong to their producing targets. Register a
# new whole-file producer here; doc-region targets come only from their YAML
# registry and must never be repeated here. Unregistered outputs are not checked.
GENERATED_OUTPUTS.generate-skill-descriptions := 'plugins/*/plugin.yaml' 'plugins/*/plugin.json'
GENERATED_OUTPUTS.generate-gate-inventory := 'plugins/weft-local/plugin.yaml'
GENERATED_OUTPUTS.generate-m0-coverage-tables := 'internal/daemon/escalation/m0_coverage_sites_generated.go' 'plugins/weft-local/internal/storage/sqlite/m0_coverage_sites_generated.go'
GENERATED_OUTPUTS.generate-lifecycle := 'plugins/weft-local/internal/model/*_generated.go'
GENERATED_OUTPUTS.generate-sdlc-scoring := 'sdlc-contract/workflows/software-engineering.yaml' 'sdlc-contract/workflows/release-lifecycle.yaml'
GENERATED_OUTPUTS.generate-schemas := 'plugins/weft-local/schemas/*.json' 'plugins/weft-local/schemas/full/*.json' 'plugins/weft-local/internal/paramcontract/consumed.json' 'plugins/weft-local/internal/paramcontract/decision_recording.json'
GENERATED_OUTPUTS.generate-tool-vocabulary := 'sdlc-contract/toolvocab/vocabulary.json'
GENERATED_OUTPUTS.generate-served-docs := 'internal/mcp/docs/plugin-environment-and-transport.md'
GENERATED_OUTPUTS.generate-weft-process := '.weft/process.yaml'
GENERATED_OUTPUT_PRODUCERS = $(patsubst GENERATED_OUTPUTS.%,%,$(sort $(filter GENERATED_OUTPUTS.%,$(.VARIABLES))))

.PHONY: print-generated-whole-file-outputs
# NUL-delimited producer/pathspec pairs; no shell glob expansion. Recursive dry
# run validates producer targets without executing their generators.
print-generated-whole-file-outputs:
	@$(if $(strip $(GENERATED_OUTPUT_PRODUCERS)),,$(error empty whole-file generator registry))
	@$(foreach p,$(GENERATED_OUTPUT_PRODUCERS),$(if $(strip $(GENERATED_OUTPUTS.$(p))),,$(error empty outputs for $(p))))
	@$(MAKE) --no-print-directory -n $(GENERATED_OUTPUT_PRODUCERS) >/dev/null
	@$(foreach p,$(GENERATED_OUTPUT_PRODUCERS),for path in $(GENERATED_OUTPUTS.$(p)); do printf '%s\0%s\0' '$(p)' "$$path"; done;)

# Regenerate only in a private snapshot, then compare working content and HEAD.
# Explicit make generate still writes in place; verification never repairs edits.
verify-generated:
	@internal/scripts/verify-generated-drift --check .

# Backend isolation controls plus the real target, registry and output coverage
# in a disposable repository. No selftest mutation touches this checkout.
verify-generated-selftest:
	@internal/scripts/verify-generated-drift --selftest .

# stage-bundled-package writes the bundled-plugin staging tree under
# internal/plugin/bundled/staged/ and inventory.json beside it. The output is
# embedded into the host binary by internal/plugin/bundled.
stage-bundled-package:
	internal/scripts/stage-bundled-package

# stage-bundled-package-selftest proves the staging collision guard actually
# fires on a known offender. A guard that always returns OK is no guard at all.
#
# Writes an intentional task-lifecycle.md collision at a UNIQUE per-process temp
# path OUTSIDE the repo tree, feeds its directory to the REAL staging script via
# STAGE_BUNDLED_SELFTEST_EXTRA_DOC_DIR, and directs all generated output into the
# same scratch tree so neither the committed package nor inventory is touched.
# The test asserts the run exits non-zero AND names the colliding destination.
stage-bundled-package-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_stage_bundled_selftest.XXXXXX")"; \
	offender="$$scratchdir/task-lifecycle.md"; \
	out_root="$$scratchdir/out"; \
	colliding_path="$$out_root/staged/weft-local/docs/task-lifecycle.md"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	printf '%s\n' 'intentional staged basename collision' > "$$offender"; \
	output="$$(STAGE_BUNDLED_SELFTEST_EXTRA_DOC_DIR="$$scratchdir" STAGE_BUNDLED_OUT_ROOT="$$out_root" internal/scripts/stage-bundled-package 2>&1)"; status=$$?; \
	if [ $$status -eq 0 ]; then \
		echo "ERROR: stage-bundled-package-selftest: guard did NOT fire on intentional offender."; \
		echo "       internal/scripts/stage-bundled-package is broken — it must reject duplicate staged basenames."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	if ! printf '%s\n' "$$output" | grep -Fq "$$colliding_path"; then \
		echo "ERROR: stage-bundled-package-selftest: guard failed without naming the colliding path."; \
		printf '%s\n' "$$output"; \
		exit 1; \
	fi; \
	echo "stage-bundled-package-selftest: OK (guard correctly rejected a colliding staged basename)"

# verify-bundled-package re-runs the stage step and fails when the staged tree
# or inventory differs from the deterministic generated output. The former
# recursive `diff -x 'weft-local'` matched basenames at every level, pruned the
# staged tree's only child, and silently compared nothing. Copying the committed
# tree and removing only its gitignored binary permits an unfiltered diff that
# also covers any future bundled plugins. The target also enforces the aggregate
# cap and required manifest/binary inventory slots.
BUNDLED_PATHS := internal/plugin/bundled/staged internal/plugin/bundled/inventory.json
verify-bundled-package:
	@set -e; \
	tmp_dir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_verify_bundled.XXXXXX")"; \
	cleanup() { rm -rf "$$tmp_dir"; }; \
	trap cleanup EXIT INT TERM; \
	missing=false; \
	for path in $(BUNDLED_PATHS); do \
		if [ ! -e "$$path" ]; then \
			echo "ERROR: bundled-plugin staging artifact missing before verification: $$path"; \
			missing=true; \
		fi; \
	done; \
	if [ "$$missing" = "true" ]; then \
		echo "Run 'make stage-bundled-package' and commit the result."; \
		exit 1; \
	fi; \
	STAGE_BUNDLED_OUT_ROOT="$$tmp_dir" internal/scripts/stage-bundled-package >/dev/null; \
	rm -rf "$$tmp_dir/committed"; \
	cp -R internal/plugin/bundled/staged "$$tmp_dir/committed"; \
	rm -f "$$tmp_dir/committed/weft-local/bin/weft-local"; \
	cap=$$(go run ./internal/scripts/bundledcap) || { echo "ERROR: failed to read bundled cap"; exit 1; }; \
	internal/scripts/verify-bundled-compare "$$tmp_dir/staged" "$$tmp_dir/committed" "$$tmp_dir/inventory.json" internal/plugin/bundled/inventory.json "$$cap"

# verify-bundled-package-selftest proves verify-bundled-package's comparison
# actually refuses each class of violation it claims to catch. A guard that only
# ever reports OK is no guard at all.
#
# It drives the SAME comparison code the target runs
# (internal/scripts/verify-bundled-compare) over small SYNTHETIC fresh/committed
# trees, so it never runs the real staging script (too slow for `make check`) and
# never touches the committed package or this repository.
#
# ARM A1 content drift         : bytes differ between fresh and committed tree.
# ARM A2 inventory mismatch    : committed inventory disagrees with staged content.
# ARM A3 over cap              : aggregate exceeds the cap argument.
# ARM A4 missing manifest entry: no staged/weft-local/plugin.yaml entry.
# ARM A5 no binary             : zero non-empty entries under staged/weft-local/bin/.
# ARM A6 malformed numbers     : unreadable aggregate, and cap that is not a
#                                positive integer (0 included) -> MUST refuse, so
#                                "cannot evaluate" never resolves to PASS.
# ARM A7 POSITIVE CONTROL      : fully consistent trees -> exit 0 and the OK line.
# ARM A12 jq not on PATH       : a consistent package checked with a PATH that
#                                resolves every tool the guard needs except jq ->
#                                exit 2 naming jq (environment, not a finding). It
#                                runs before every shared-failure arm.
# Without A7 the selftest could not tell a working guard from one that refuses
# everything.
#
# PORTABILITY: make_fixture's jq program MUST stay on one logical line. make 3.81
# COLLAPSES a backslash-newline inside a recipe (so a multi-line quoted program is
# silently repaired and passes locally) while GNU Make 4.x PRESERVES it
# and hands the raw backslash-newline to jq, which fails to compile. A continuation
# inside that quoted program is valid here and broken in CI. Do not reformat it.
verify-bundled-package-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_verify_bundled_selftest.XXXXXX")"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	make_fixture() { \
		d="$$1"; agg="$$2"; manifest="$$3"; binfull="$$4"; \
		mkdir -p "$$d/fresh/staged/weft-local/bin" "$$d/committed/staged/weft-local/bin"; \
		printf 'manifest body\n' > "$$d/fresh/staged/weft-local/plugin.yaml"; \
		printf 'bin body\n' > "$$d/fresh/staged/weft-local/bin/weft-local.placeholder"; \
		cp -R "$$d/fresh/staged/." "$$d/committed/staged/"; \
		jq -n --argjson agg "$$agg" --argjson manifest "$$manifest" --argjson binfull "$$binfull" '{aggregate_size_bytes: $$agg, entries: ([{path:"staged/weft-local/docs/a.md", size_bytes:10, sha256:"aa"}] + (if $$manifest==1 then [{path:"staged/weft-local/plugin.yaml", size_bytes:100, sha256:"bb"}] else [] end) + (if $$binfull==0 then [{path:"staged/weft-local/bin/weft-local.placeholder", size_bytes:0, sha256:"cc"}] else [{path:"staged/weft-local/bin/weft-local.placeholder", size_bytes:82, sha256:"cc"}] end))}' > "$$d/fresh/inventory.json"; \
		cp "$$d/fresh/inventory.json" "$$d/committed/inventory.json"; \
	}; \
	run_guard() { internal/scripts/verify-bundled-compare "$$1/fresh/staged" "$$1/committed/staged" "$$1/fresh/inventory.json" "$$1/committed/inventory.json" "$$2" 2>&1; }; \
	arm_fail() { echo "ERROR: verify-bundled-package-selftest: $$1"; exit 1; }; \
	\
	p="$$scratchdir/a7"; make_fixture "$$p" 5000 1 1; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 0 ] || arm_fail "A7 (positive control): guard exit = $$rc, want 0 -- a guard that refuses a consistent package is broken."; \
	a7_bin="$$(jq '[.entries[] | select(.path | startswith("staged/weft-local/bin/")) | select(.size_bytes > 0)] | length' "$$p/fresh/inventory.json")"; \
	printf '%s\n' "$$out" | grep -Fq "verify-bundled-package: OK (aggregate=5000 bytes; inventory well-formed: manifest entry present, $$a7_bin non-empty entries under staged/weft-local/bin/; a runnable binary is not established here)" || arm_fail "A7 (positive control): missing the OK line naming what was actually established (want aggregate=5000, $$a7_bin non-empty bin entry)."; \
	\
	p="$$scratchdir/a12"; make_fixture "$$p" 5000 1 1; \
	nojq="$$scratchdir/a12-path"; mkdir -p "$$nojq"; \
	for tool in bash diff cmp sed git; do tp="$$(command -v "$$tool")" || arm_fail "A12 (jq not on PATH): cannot resolve $$tool to build the jq-free PATH."; ln -s "$$tp" "$$nojq/$$tool"; done; \
	[ -e "$$nojq/jq" ] && arm_fail "A12 (jq not on PATH): the jq-free PATH still resolves jq."; \
	out="$$(PATH="$$nojq" internal/scripts/verify-bundled-compare "$$p/fresh/staged" "$$p/committed/staged" "$$p/fresh/inventory.json" "$$p/committed/inventory.json" 10000 2>&1)"; rc=$$?; \
	[ "$$rc" -eq 2 ] || arm_fail "A12 (jq not on PATH): guard exit = $$rc, want exactly 2 -- an absent jq is an environment failure, not a finding."; \
	printf '%s\n' "$$out" | grep -Fq 'jq is not on PATH' || arm_fail "A12 (jq not on PATH): refusal did not name jq."; \
	printf '%s\n' "$$out" | grep -Fq 'could not read' && arm_fail "A12 (jq not on PATH): reached an inventory-read refusal instead of the jq resolution check."; \
	\
	p="$$scratchdir/a1"; make_fixture "$$p" 5000 1 1; \
	printf 'different\n' > "$$p/fresh/staged/weft-local/plugin.yaml"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A1 (content drift): guard exit = $$rc, want exactly 1."; \
	printf '%s\n' "$$out" | grep -Fq 'staged tree differs from generated output' || arm_fail "A1 (content drift): refusal message missing."; \
	printf '%s\n' "$$out" | grep -Fq 'plugin.yaml' || arm_fail "A1 (content drift): refusal did not name the offending path."; \
	\
	p="$$scratchdir/a2"; make_fixture "$$p" 5000 1 1; \
	jq '.aggregate_size_bytes = 9999' "$$p/committed/inventory.json" > "$$p/committed/inventory.json.tmp" && mv "$$p/committed/inventory.json.tmp" "$$p/committed/inventory.json"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A2 (inventory mismatch): guard exit = $$rc, want exactly 1."; \
	printf '%s\n' "$$out" | grep -Fq 'inventory differs from staged content' || arm_fail "A2 (inventory mismatch): refusal message missing."; \
	\
	p="$$scratchdir/a3"; make_fixture "$$p" 1000000 1 1; \
	out="$$(run_guard "$$p" 100)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A3 (over cap): guard exit = $$rc, want exactly 1."; \
	printf '%s\n' "$$out" | grep -Fq 'exceeds aggregate cap (100 bytes)' || arm_fail "A3 (over cap): refusal did not name the cap."; \
	\
	p="$$scratchdir/a4"; make_fixture "$$p" 5000 0 1; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A4 (missing manifest entry): guard exit = $$rc, want exactly 1."; \
	printf '%s\n' "$$out" | grep -Fq 'missing the weft-local manifest entry' || arm_fail "A4 (missing manifest entry): refusal message missing."; \
	\
	p="$$scratchdir/a5"; make_fixture "$$p" 5000 1 0; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A5 (no binary): guard exit = $$rc, want exactly 1."; \
	printf '%s\n' "$$out" | grep -Fq 'no non-empty entry under staged/weft-local/bin/' || arm_fail "A5 (no binary): refusal message missing."; \
	\
	p="$$scratchdir/a6a"; make_fixture "$$p" 5000 1 1; \
	jq '.aggregate_size_bytes = "not-a-number"' "$$p/committed/inventory.json" > "$$p/committed/inventory.json.tmp" && mv "$$p/committed/inventory.json.tmp" "$$p/committed/inventory.json"; \
	cp "$$p/committed/inventory.json" "$$p/fresh/inventory.json"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A6a (malformed aggregate): guard exit = $$rc, want exactly 1 -- an unreadable number MUST NOT resolve to PASS."; \
	printf '%s\n' "$$out" | grep -Fq 'could not read aggregate_size_bytes' || arm_fail "A6a (malformed aggregate): refusal message missing."; \
	\
	p="$$scratchdir/a6b"; make_fixture "$$p" 5000 1 1; \
	out="$$(run_guard "$$p" 'not-a-number')"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A6b (malformed cap): guard exit = $$rc, want exactly 1 -- an unreadable cap MUST NOT resolve to PASS."; \
	printf '%s\n' "$$out" | grep -Fq 'bundled cap not a positive integer' || arm_fail "A6b (malformed cap): refusal message missing."; \
	out="$$(run_guard "$$p" 0)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A6b2 (zero cap): guard exit = $$rc, want exactly 1."; \
	printf '%s\n' "$$out" | grep -Fq 'bundled cap not a positive integer' || arm_fail "A6b2 (zero cap): refusal message missing."; \
	\
	p="$$scratchdir/a8"; make_fixture "$$p" 5000 1 1; \
	jq 'del(.entries)' "$$p/fresh/inventory.json" > "$$p/fresh/inventory.json.tmp" && mv "$$p/fresh/inventory.json.tmp" "$$p/fresh/inventory.json"; \
	cp "$$p/fresh/inventory.json" "$$p/committed/inventory.json"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A8 (inventory missing .entries): guard exit = $$rc, want exactly 1 -- a missing entry list MUST NOT resolve to PASS."; \
	printf '%s\n' "$$out" | grep -Fq 'missing the weft-local manifest entry' || arm_fail "A8 (inventory missing .entries): refusal did not name the reason."; \
	\
	p="$$scratchdir/a9"; make_fixture "$$p" 5000 1 1; \
	jq '.entries = null' "$$p/fresh/inventory.json" > "$$p/fresh/inventory.json.tmp" && mv "$$p/fresh/inventory.json.tmp" "$$p/fresh/inventory.json"; \
	cp "$$p/fresh/inventory.json" "$$p/committed/inventory.json"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A9 (inventory .entries is null): guard exit = $$rc, want exactly 1 -- an unreadable entry list MUST NOT resolve to PASS."; \
	printf '%s\n' "$$out" | grep -Fq 'missing the weft-local manifest entry' || arm_fail "A9 (inventory .entries is null): refusal did not name the reason."; \
	\
	p="$$scratchdir/a11"; make_fixture "$$p" 5000 1 1; \
	printf '{"aggregate_size_bytes":5,"entries":"not-an-array"}\n' > "$$p/fresh/inventory.json"; \
	cp "$$p/fresh/inventory.json" "$$p/committed/inventory.json"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A11 (jq cannot parse the inventory): guard exit = $$rc, want exactly 1 -- an unparseable inventory MUST NOT resolve to PASS."; \
	printf '%s\n' "$$out" | grep -Fq 'could not read the bundled inventory manifest entry count' || arm_fail "A11 (jq cannot parse the inventory): the 6a entry-list validation did not name the reason."; \
	printf '%s\n' "$$out" | grep -Fq 'missing the weft-local manifest entry' && arm_fail "A11 (jq cannot parse the inventory): reached 6a's missing-entry branch instead of the entry-list validation -- the arm did not isolate the validation line."; \
	\
	p="$$scratchdir/a11b"; make_fixture "$$p" 5000 1 1; \
	printf '{"aggregate_size_bytes":5,"entries":[{"path":"staged/weft-local/plugin.yaml","size_bytes":1,"sha256":"a"},null]}\n' > "$$p/fresh/inventory.json"; \
	cp "$$p/fresh/inventory.json" "$$p/committed/inventory.json"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 1 ] || arm_fail "A11b (jq cannot parse the binary entries): guard exit = $$rc, want exactly 1."; \
	printf '%s\n' "$$out" | grep -Fq 'could not read the bundled inventory binary entry count' || arm_fail "A11b (jq cannot parse the binary entries): the 6b validation did not name the reason."; \
	printf '%s\n' "$$out" | grep -Fq 'manifest entry count' && arm_fail "A11b (jq cannot parse the binary entries): the 6a validation reported; the arm did not isolate 6b."; \
	\
	p="$$scratchdir/a10"; make_fixture "$$p" 5000 1 1; \
	rm -rf "$$p/fresh/staged"; \
	out="$$(run_guard "$$p" 10000)"; rc=$$?; \
	[ "$$rc" -eq 2 ] || arm_fail "A10 (operational failure is not a finding): guard exit = $$rc, want exactly 2 -- an unevaluable staged tree must not be reported as a content finding."; \
	printf '%s\n' "$$out" | grep -Fq 'could not evaluate' || arm_fail "A10 (operational failure is not a finding): refusal did not name an evaluation failure."; \
	if printf '%s\n' "$$out" | grep -Fq 'staged tree differs'; then \
		arm_fail "A10 (operational failure is not a finding): misreported an unevaluable tree as a content finding."; \
	fi; \
	\
	echo "verify-bundled-package-selftest: OK (A1 drift, A2 inventory, A3 over-cap, A4 manifest, A5 binary, A6 malformed aggregate/cap, A8 missing .entries, A9 null .entries, A11/A11b unparseable inventory refused with exit 1; A10 unevaluable tree and A12 jq not on PATH refused with exit 2 as evaluation failures, not findings; A7 positive control exited 0)"

# verify-vendor is a documented no-op: weft does NOT vendor today, so this guard
# activates automatically if weft ever adopts vendoring (e.g. a `-mod=vendor`
# CI posture). Migrated from the dead
# .github/workflows/vendor-consistency.yml (which was itself a no-op stub).
#
# PROOF TIER: C (unproven). Its refusal branch is UNREACHABLE on this corpus:
# `if [ ! -d vendor ]` returns OK and there is no vendor/ directory, so today the
# guard cannot refuse anything. It cannot have a cheap hermetic selftest: one
# would either run `go mod vendor` inside `make check` (unacceptable cost, needs
# the module cache or network) or drive a synthetic vendor fixture while SKIPPING
# the regeneration step, which proves a weakened path rather than the guard.
# FILED, NOT DONE: this comparison half is structurally identical to
# verify-generated's (git diff over a pathspec plus git ls-files --others, same
# message shape), so if weft ever adopts vendoring the cheap move is to call
# internal/scripts/verify-generated-drift with a label argument and inherit the
# target-level proof. Deliberately not done here: the guard is inert, so the
# reuse would be unexercised code.
verify-vendor:
	@set -e; \
	if [ ! -d vendor ]; then \
		echo "verify-vendor: OK (weft has no vendor/ directory; nothing to check)"; \
		exit 0; \
	fi; \
	go mod vendor; \
	diff_clean=true; \
	git diff --quiet -- vendor/ || diff_clean=false; \
	new_files="$$(git ls-files --others --exclude-standard -- vendor/)"; \
	if [ "$$diff_clean" = "true" ] && [ -z "$$new_files" ]; then \
		echo "verify-vendor: OK"; \
		exit 0; \
	fi; \
	echo "ERROR: vendor/ is out of sync with go.mod. Run 'go mod vendor' and commit the result."; \
	if [ "$$diff_clean" = "false" ]; then echo "Modified files:"; git --no-pager diff --stat -- vendor/; fi; \
	if [ -n "$$new_files" ]; then echo "Untracked files:"; printf '%s\n' "$$new_files" | sed 's/^/  /'; fi; \
	exit 1

# verify-module-selfcontained proves each module in go.work's `use` block
# declares every requirement in its OWN go.mod, by running `go build ./...` and
# `go vet ./...` in each one with GOWORK=off. Both commands are required because
# `go build` ignores _test.go files: a module whose go.mod omits a dependency
# imported only from a test file builds green and would pass a build-only guard.
# `go vet` type-checks test files and fails on exactly that missing requirement.
#
# This is a DIFFERENT claim from check-modules: check-modules runs
# `go test ./...` with the workspace ACTIVE, so resolution flows through
# go.work and a module whose import is satisfied only by a SIBLING workspace
# module compiles and tests green while its go.mod is incomplete. That class of
# defect is structurally invisible from inside the workspace (core/go.mod once
# omitted github.com/google/uuid, supplied by the root module, and every
# workspace-resolved build passed) but breaks consumers that resolve the module
# standalone — a downstream consumer vendors core and sdlc-contract separately.
#
# It sits with the cheap drift guards near the front of check-impl for the same
# reason they do: a missing requirement fails fast and deterministically, so it
# should fail before the heavy suite rather than after it. The module list is
# read from go.work at RUNTIME, so a fourth workspace module is covered
# automatically.
verify-module-selfcontained:
	internal/scripts/prepare-publication-modules --run-standalone go run ./tools/verify-module-selfcontained

# The standalone guard uses the checked first-cut artifacts. Workspace
# builds resolve both modules through go.work.
.PHONY: prepare-publication-modules refresh-publication-sums prune-publication-cache
prepare-publication-modules:
	internal/scripts/prepare-publication-modules

refresh-publication-sums:
	internal/scripts/prepare-publication-modules --refresh-sums

# prune-publication-cache is an EXPLICIT maintainer command; it is never run by
# prepare-publication-modules or any gate. Other checkouts on the same host pin
# other prospective digests, so pruning them automatically would force a
# re-download on every checkout switch. PRUNE_DRY_RUN=1 previews without
# removing anything. See tools/prune-publication-cache.
prune-publication-cache:
	go run ./tools/prune-publication-cache

# verify-module-selfcontained-selftest proves the guard DISCRIMINATES, not just
# that one offender is rejected. It builds THREE synthetic scratch workspaces,
# each with a go.work and two tiny modules, and runs the REAL guard binary
# against all three:
#   1) module B imports A from PRODUCTION code and B's go.mod omits the
#      require/replace — guard must exit EXACTLY 1 and NAME module B;
#   2) module B imports A from a _test.go ONLY, with production code that
#      compiles cleanly and no require — build alone would pass, so this arm
#      only passes if the guard also vets (finding-1 discrimination);
#   3) the same workspace with B's go.mod corrected — guard must exit 0.
# Arm 1 asserts the exit code is exactly 1, not merely non-zero: a guard that
# exited 2 for an operational reason would otherwise satisfy the arm while
# proving nothing about detection. Without arm 3 the selftest would prove only
# that the guard can fail, not that it discriminates. All arms are hermetic —
# synthetic modules with no external dependencies and no network — and live
# under a unique mktemp scratch dir, so the real working tree is never touched.
#
# The arms run the BUILT GUARD BINARY directly rather than `$(MAKE)
# verify-module-selfcontained`, and that is load-bearing, not a style choice:
# make flattens EVERY recipe failure to its own exit status 2, so the guard's
# three-state contract (1 = a module does not build or vet, 2 = operational
# refusal) is unobservable through a make target. Arm 1's `-eq 1` assertion
# would be impossible to write against `$(MAKE)`, and arms that accepted any
# non-zero would stop distinguishing detection from refusal. Do not "simplify"
# these arms to call the make target.
verify-module-selfcontained-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_module_selfcontained_selftest.XXXXXX")"; \
	scratchdir="$$(cd "$$scratchdir" && pwd -P)"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	guard="$$scratchdir/verify-module-selfcontained"; \
	if ! go build -o "$$guard" ./tools/verify-module-selfcontained; then \
		echo "ERROR: verify-module-selfcontained-selftest: failed to build guard binary."; \
		exit 1; \
	fi; \
	write_workspace() { \
		root="$$1"; scenario="$$2"; \
		mkdir -p "$$root/moda" "$$root/modb"; \
		printf 'module example.com/moda\n\ngo 1.24.0\n' > "$$root/moda/go.mod"; \
		printf 'package moda\n\nfunc Value() string { return "a" }\n' > "$$root/moda/moda.go"; \
		printf 'module example.com/modb\n\ngo 1.24.0\n' > "$$root/modb/go.mod"; \
		printf 'go 1.24.0\n\nuse (\n\t./moda\n\t./modb\n)\n' > "$$root/go.work"; \
		case "$$scenario" in \
		  missing_prod) printf 'package modb\n\nimport "example.com/moda"\n\nfunc Use() string { return moda.Value() }\n' > "$$root/modb/modb.go" ;; \
		  missing_test) printf 'package modb\n\nfunc Use() string { return "b" }\n' > "$$root/modb/modb.go"; \
		    printf 'package modb\n\nimport (\n\t"testing"\n\n\t"example.com/moda"\n)\n\nfunc TestUse(t *testing.T) {\n\tif moda.Value() != "a" {\n\t\tt.Fatal("no")\n\t}\n}\n' > "$$root/modb/modb_test.go" ;; \
		  ok) printf 'package modb\n\nimport "example.com/moda"\n\nfunc Use() string { return moda.Value() }\n' > "$$root/modb/modb.go"; \
		    printf 'require example.com/moda v0.0.0\n\nreplace example.com/moda => ../moda\n' >> "$$root/modb/go.mod" ;; \
		  *) echo "ERROR: unknown scenario $$scenario"; exit 1 ;; \
		esac; \
	}; \
	bad="$$scratchdir/bad"; testonly="$$scratchdir/testonly"; good="$$scratchdir/good"; \
	write_workspace "$$bad" missing_prod; \
	bad_out="$$(exec 2>&1; cd "$$bad" && "$$guard")"; bad_rc=$$?; \
	write_workspace "$$testonly" missing_test; \
	testonly_out="$$(exec 2>&1; cd "$$testonly" && "$$guard")"; testonly_rc=$$?; \
	write_workspace "$$good" ok; \
	good_out="$$(exec 2>&1; cd "$$good" && "$$guard")"; good_rc=$$?; \
	if [ "$$bad_rc" -eq 0 ]; then \
		echo "ERROR: verify-module-selfcontained-selftest: arm 1: guard did NOT fire on a module whose go.mod omits a production-code requirement."; \
		printf '%s\n' "$$bad_out"; \
		exit 1; \
	fi; \
	if [ "$$bad_rc" -ne 1 ]; then \
		echo "ERROR: verify-module-selfcontained-selftest: arm 1: guard exit = $$bad_rc, want exactly 1 (a 2 would mean it refused operationally and proved no detection)."; \
		printf '%s\n' "$$bad_out"; \
		exit 1; \
	fi; \
	if ! printf '%s\n' "$$bad_out" | grep -Fq "$$bad/modb"; then \
		echo "ERROR: verify-module-selfcontained-selftest: arm 1: guard failed without naming the offending module directory."; \
		printf '%s\n' "$$bad_out"; \
		exit 1; \
	fi; \
	if [ "$$testonly_rc" -ne 1 ]; then \
		echo "ERROR: verify-module-selfcontained-selftest: arm 2: guard exit = $$testonly_rc, want exactly 1 on a module whose missing requirement is imported ONLY from a _test.go (build alone would pass)."; \
		printf '%s\n' "$$testonly_out"; \
		exit 1; \
	fi; \
	if ! printf '%s\n' "$$testonly_out" | grep -Fq "$$testonly/modb"; then \
		echo "ERROR: verify-module-selfcontained-selftest: arm 2: guard failed without naming the test-only offending module directory."; \
		printf '%s\n' "$$testonly_out"; \
		exit 1; \
	fi; \
	if [ "$$good_rc" -ne 0 ]; then \
		echo "ERROR: verify-module-selfcontained-selftest: arm 3: guard rejected a correctly-declared workspace (positive control failed)."; \
		printf '%s\n' "$$good_out"; \
		exit 1; \
	fi; \
	echo "verify-module-selfcontained-selftest: OK (production-code arm and test-only arm both named the offending module; positive control passed)"

# generate-sdlc-scoring splices the shared plan_review scoring block from the
# single-source snippet into both contract lifecycle YAMLs and renders the
# task reviewer guidance from the validation table.
generate-sdlc-scoring:
	@set -e; line="$$(go run ./plugins/weft-local/internal/tools/gendocregions verdict-severity)"; \
	go run ./tools/gen-plan-review-scoring --verdict-line "$$line" --snippet sdlc-contract/workflows/snippets/plan_review_scoring.yaml --target sdlc-contract/workflows/software-engineering.yaml --target sdlc-contract/workflows/release-lifecycle.yaml

# generate-lifecycle reads lifecycle YAMLs, so depend on scoring first for make -j ordering.
generate-lifecycle: generate-sdlc-scoring
	go generate ./plugins/weft-local/internal/model

.PHONY: generate-tool-vocabulary
generate-tool-vocabulary:
	cd sdlc-contract && go run ./cmd/gentoolvocab

# generate-schemas regenerates the static MCP discovery JSON schemas that
# are derived from full definitions and Go suppression/consumption sources.
# Task update_fields comes from taskschema.SupportedUpdateFields. The verify-generated CI
# guard fails if the committed schema is hand-edited or out of sync.
generate-schemas: generate-gate-inventory
	go generate ./plugins/weft-local/schemas

# test (and its variants) depend on stage-bundled-binary so the embedded
# bundled plugin binary exists before `go test` compiles the embedding package;
# without it host-boot tests fail (see stage-bundled-binary comment). The
# dependency is attached to each test target directly (not only via `check`) so
# it holds under `make -j` parallel builds.
TIMING_SENSITIVE_PKGS := ./internal/app/... ./internal/plugin/... ./test/e2e/...
TIMING_SENSITIVE_PKG_RE := /internal/app($$|/)|/internal/plugin($$|/)|/test/e2e($$|/)
ROOT_TEST_PATTERN := ./...
INTEGRATION_TEST_TAG := integration
INTEGRATION_TEST_PATTERN := ./test/integration/...
NESTED_TEST_PATTERN := ./...
PARITY_APP_PKGS := ./internal/app/...
PARITY_MODEL_PKGS := ./plugins/weft-local/model/...
PARITY_INTEGRATION_PKGS := ./test/integration/...

# These packages boot stdio plugins and local workers, and have timing-sensitive
# handshake/worker tests that can starve under a CI runner's parallel load.
# Keep the rest of the suite parallel, but serialize these packages so CI does
# not reintroduce plugin boot flakes.
# Keep the package split common to normal, verbose, race and coverage runs.
# Capture go list separately so a failing discovery cannot silently select ./....
define test_parallel_packages
all_pkgs="$$(go list $(ROOT_TEST_PATTERN))" || exit $$?; \
parallel_pkgs="$$(printf '%s\n' "$$all_pkgs" | grep -vE '$(TIMING_SENSITIVE_PKG_RE)')" || exit $$?; \
$(if $(2),parallel_pkgs="$$(printf '%s\n' "$$parallel_pkgs" | grep -vxF$(foreach p,$(2), -e $(p)))" || [ $$? -eq 1 ] || exit 2; [ -n "$$parallel_pkgs" ] || exit 0; )$(call test_parallel_command,$(1),$$parallel_pkgs)
endef

test_parallel_command = go run ./tools/cli-test-build-context -- test -timeout=$(GO_TEST_TIMEOUT) $(1) $(2)
ROOT_TEST_FLAGS := -count=1

# Keep package limits explicit for each test runner.
# GO_TEST_TIMEOUT_DEFAULT is the per-package timeout the budgets in
# test/package-budgets.json are derived from. It is separate from the effective
# GO_TEST_TIMEOUT because a runner may raise that to buy headroom (CI sets it to
# 30m); widening the safety timeout must not silently widen a recorded budget.
GO_TEST_TIMEOUT_DEFAULT ?= 10m
GO_TEST_TIMEOUT ?= $(GO_TEST_TIMEOUT_DEFAULT)
SERIAL_TEST_TIMEOUT ?= 15m
CANARY_GO_TEST_TIMEOUT ?= 60s

# CHECK_PACKAGE_BUDGET_FILE is where make check's `test` leg records the
# per-package `go test -json` Elapsed events that check-package-budgets reads.
# It lives under the gitignored build output (dist/), never the operator's HOME
# and never a committed path.
CHECK_PACKAGE_BUDGET_FILE ?= $(CURDIR)/dist/test-package-budgets.jsonl

.PHONY: print-test-timeouts
print-test-timeouts:
	@printf '{"default":"%s","serial":"%s","canary":"%s"}\n' "$(GO_TEST_TIMEOUT)" "$(SERIAL_TEST_TIMEOUT)" "$(CANARY_GO_TEST_TIMEOUT)"

# check-package-budgets enforces the heavy-package budgets in
# test/package-budgets.json. `test` is an EXPLICIT prerequisite so the timing
# file cannot be read before it exists. The `test` target exports the capture
# path and clears any stale file before its legs run, so the timings always come
# from this run (never a leftover from an earlier one).
# A recorded package omitted by a path-filtered check is reported as skipped.
.PHONY: check-package-budgets check-package-budgets-selftest
check-package-budgets: test
	@go run ./tools/check-package-budgets --ledger test/package-budgets.json --timings $(CHECK_PACKAGE_BUDGET_FILE)

check-package-budgets-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/check-package-budgets

test_serial_command = go run ./tools/e2e-test run -timeout="$(SERIAL_TEST_TIMEOUT)" -count=1 -p=1 -parallel=1 $(1) $(2)

# Run each leg in its own subshell so package discovery can exit without
# skipping the serialized leg. Guard both statuses even under shell errexit.
define test_run_legs
( test_status=0; \
	( $(1) \
	) || test_status=$$?; \
	( $(2) \
	) || test_status=$$?; \
	exit "$$test_status" )
endef

# Snapshot unit tests import only the copy helper; acquisition and make build never run.
.PHONY: test-ah-source-snapshot
test-ah-source-snapshot:
	cd test/e2e/testdata/ah && python3 -B -m unittest test_snapshot

# test never accepts a cached pass (-count=1, as check-modules and the e2e runner
# already do). The cache keys a result on the files the test process opened, so a
# test that reads a changed file through a subprocess replays a stale pass:
# internal/cli/processtest builds pluginserver with `go test -c` and passed
# from cache on a tree where that build failed. Measured on the gate host
# (2026-11-21), a fully uncached make check took 3512 s against 3575 s cached,
# so opting out was free. TestGateTestInvocationsAreUncached pins this.
#
# The `test` target itself exports the package-timing capture path and removes
# any stale timing file before its legs run. A `test` reached through any other
# prerequisite order (a bare `make test`, `make test check-package-budgets`, or
# -j) therefore still records this run's timings; a run that captures nothing
# leaves no file, which check-package-budgets reads as could-not-evaluate,
# never as a pass. Do not fold this into test_parallel_command: check-shard
# pins that template byte-for-byte.
test: stage-bundled-binary
	@export WEFT_PACKAGE_TIMING_OUT="$(CHECK_PACKAGE_BUDGET_FILE)"; \
	rm -f "$(CHECK_PACKAGE_BUDGET_FILE)"; \
	$(call test_run_legs,\
		$(call test_parallel_packages,$(ROOT_TEST_FLAGS)$(check_skip_flag),$(check_default_packages)),\
		$(check_serial_exclusions)$(call test_serial_command,$(strip $(check_skip_flag)$(if $(check_default_packages), $$serial_excludes)),$(TIMING_SENSITIVE_PKGS)))

test-v: stage-bundled-binary
	@$(call test_run_legs,$(call test_parallel_packages,-v),$(call test_serial_command,-v,$(TIMING_SENSITIVE_PKGS)))

test-race: stage-bundled-binary
	@$(call test_run_legs,$(call test_parallel_packages,-race),$(call test_serial_command,-race,$(TIMING_SENSITIVE_PKGS)))

# test-integration EXECUTES the `integration`-tagged suite under test/integration/.
# `make test` builds ./... without the integration tag, and `vet` only COMPILES
# the tagged files — so without this target an integration test can pass vet yet
# fail at runtime undetected (a stale plugin-lifecycle fixture drifted this way
# until the manifest validator started requiring `binary` for stdio transport).
# Serialized (-p 1 -parallel 1) because these spawn real plugin subprocesses;
# -count=1 defeats the cache per feedback_make_test_cache_masks_failures.
test-integration: stage-bundled-binary
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 -p 1 -parallel 1 -tags $(INTEGRATION_TEST_TAG) $(INTEGRATION_TEST_PATTERN)

# Failed test runs can leave no profile or an incomplete final record. Render
# the usable coverage before reporting the test status.
# The awk program's backslash-newlines join its lines, so every pattern carries
# an explicit action: mawk (Debian/Ubuntu's awk) rejects a bare pattern followed
# by END on the same logical line, which BSD awk accepts.
test-cover: stage-bundled-binary
	@set -e; \
	profiles="$$(mktemp -d)"; trap 'rm -rf "$$profiles"' EXIT; \
	test_status=0; \
	$(call test_run_legs,\
		$(call test_parallel_packages,-coverprofile="$$profiles/parallel.out"),\
		$(call test_serial_command,-coverprofile="$$profiles/serialized.out",$(TIMING_SENSITIVE_PKGS))) || test_status=$$?; \
	set --; \
	for profile in "$$profiles/parallel.out" "$$profiles/serialized.out"; do \
		if [ -s "$$profile" ]; then set -- "$$@" "$$profile"; fi; \
	done; \
	coverage_status=0; \
	if rm -f coverage.out coverage.html && [ "$$#" -gt 0 ] && awk '\
		FNR == 1 { \
			valid = /^mode: (set|count|atomic)$$/; \
			if (valid && !mode) { mode = $$0; print mode } \
			if (valid && mode != $$0) exit 1; \
			next \
		} \
		valid && /^.+:[0-9]+\.[0-9]+,[0-9]+\.[0-9]+ [0-9]+ [0-9]+$$/ { print } \
		END { if (!mode) exit 1 }' "$$@" > "$$profiles/merged.out"; then \
		mv "$$profiles/merged.out" coverage.out && \
			go tool cover -html=coverage.out -o coverage.html || coverage_status=$$?; \
	else \
		echo "test-cover: could not merge coverage profiles" >&2; \
		coverage_status=1; \
	fi; \
	if [ "$$test_status" -ne 0 ]; then exit "$$test_status"; fi; \
	exit "$$coverage_status"

# vet also compiles the `integration`-tagged files under test/integration/.
# Nothing else builds that tag, so without this line a tagged test file can
# rot silently (R3 D6 found one that no longer compiled after the D1
# ComponentMap migration).
vet:
	go vet ./...
	go vet -tags integration ./test/integration/

# RESOLVE_GOLANGCI_LINT resolves the pinned linter at RECIPE time (not parse
# time) into $$bin, through internal/scripts/golangci-lint-bin — the SINGLE
# source of truth for pin validation, the checksum-keyed install directory and
# the install receipt. Only that verified install is used, never an ambient
# binary on PATH. The path is absolute because the `lint` recipe `cd`s into
# each workspace module.
#
# Recipe time, not `:= $(shell ...)`, for two reasons: an override like
# `make verify-golangci-lint-version GOLANGCI_LINT_VERSION=x` must be evaluated
# on the run that uses it, and `make install-golangci-lint
# verify-golangci-lint-version` must not verify a resolution made before the
# install. Only exit 3 from the helper means "absent" (skip hint); every other
# non-zero exit is an evaluation failure whose stderr is propagated — an
# invalid pin must report the helper's own refusal, not a false "not found".
#
# Each consumer places this fragment at the start of a recipe line and follows
# it with `;`, so the caller's next statement runs in the same shell with `bin`
# set.
define RESOLVE_GOLANGCI_LINT
rc=0; \
bin="$$(internal/scripts/golangci-lint-bin resolve "$(GOLANGCI_LINT_VERSION)")" || rc=$$?; \
if [ "$$rc" -eq 3 ]; then \
	echo "ERROR: golangci-lint not found in the pinned install dir."; \
	echo "       Install the pinned version:"; \
	echo "         make install-golangci-lint"; \
	exit 1; \
elif [ "$$rc" -ne 0 ]; then \
	echo "ERROR: internal/scripts/golangci-lint-bin resolve failed (exit $$rc); cannot evaluate the pinned golangci-lint; refusing." >&2; \
	exit 1; \
fi
endef

# install-golangci-lint installs the pinned release through the shared helper:
# it refuses a module whose checksum differs from internal/scripts/golangci-lint.sum,
# builds it into the checksum-keyed cache directory (never ~/go/bin) and writes
# the receipt RESOLVE_GOLANGCI_LINT verifies. The pin is validated before any
# directory is derived, so an empty or malformed pin creates nothing.
.PHONY: install-golangci-lint
install-golangci-lint:
	@internal/scripts/golangci-lint-bin install "$(GOLANGCI_LINT_VERSION)"

# verify-golangci-lint-version asserts the RESOLVED golangci-lint matches the
# pinned GOLANGCI_LINT_VERSION. golangci-lint v2 requires version: "2" in the
# config; a mismatched binary produces "unsupported version" errors or silently
# skips linting. The pre-commit hook reads this same pinned version through
# print-golangci-lint-version and resolves its binary through the same helper.
.PHONY: print-golangci-lint-version
print-golangci-lint-version:
	@printf '%s\n' "$(GOLANGCI_LINT_VERSION)"

verify-golangci-lint-version:
	@$(RESOLVE_GOLANGCI_LINT); \
	got="$$("$$bin" --version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1 || true)"; \
	want="$$(echo "$(GOLANGCI_LINT_VERSION)" | sed 's/^v//')"; \
	if [ "$$got" != "$$want" ]; then \
		echo "ERROR: golangci-lint version mismatch: have '$$got', need '$(GOLANGCI_LINT_VERSION)'."; \
		echo "       selected: $$bin"; \
		echo "       Install the pinned version:"; \
		echo "         make install-golangci-lint"; \
		exit 1; \
	fi

# The pinned linter embeds its schema. Both consumers share the same verifier;
# the negative control uses the real binary with unreachable proxy endpoints.
verify-golangci-lint-config: verify-golangci-lint-version
	@$(RESOLVE_GOLANGCI_LINT); \
	internal/scripts/golangci-config-verify "$$bin" 2>&1 || { echo "ERROR: .golangci.yml failed validation — fix before linting."; exit 1; }

# Missing pinned binaries are an explicit skip, never a silent acceptance.
verify-golangci-lint-config-selftest:
	go test -v -count=1 -p 2 ./internal/scripts -run '^TestGolangciConfig'

# verify-golangci-lint-version-selftest proves the REAL pre-commit hook refuses
# failed, empty and malformed pin lookups, and accepts a valid release pin. It
# also proves the versioned-first binary resolution end to end: with a WRONG
# golangci-lint first on PATH and the pinned one at the versioned path, the hook
# selects the VERSIONED one and passes; with a WRONG golangci-lint on PATH and
# no versioned copy, it refuses on the mismatch (the versioned binary is selected
# first, so it is never silently replaced); with NO binary anywhere, the hook
# keeps its ADR 0006 skip-with-message behaviour. A helper that exits 2, and a
# MISSING helper, both make the hook refuse rather than skip (it fails closed on
# any non-zero resolve rc other than the helper's exit-3 "absent" signal). The
# install target's empty/malformed-pin refusal (and its no-directory side
# effect) is proven here too, along with versioned-first resolution through the
# verify-golangci-lint-version target itself.
#
# The invalid-pin make-resolve arm additionally asserts the misleading
# "golangci-lint not found" hint is ABSENT: the resolve fragment collapses EVERY
# non-zero helper rc into that hint when it regresses, and grepping only for the
# helper's own pin text would still pass then (the helper emits it itself).
#
# NOTE: the recipe is one backslash-continued logical line, so it holds NO `#`
# comments — make strips from `#` to the end of the LOGICAL line and would drop
# the remainder of the recipe. The hook, install-ok and make-resolve arms derive
# their pin ($$pin) and fake version from $(GOLANGCI_LINT_VERSION), so a pin bump
# needs no edit here. The pin-FORMAT arms (the four pin-lookup arms and the
# malformed install arm) use the fixed synthetic pins v9.9.9 / 9.9.9: they test
# pin syntax, not the real release, so they deliberately do not look like it.
#
# Like lint-gofmt-selftest, fixtures live in a unique temp directory, never in
# tracked files. A make shim supplies independent literal pins without needing
# golangci-lint; it also handles the unconditional lint-comment-id-leak call.
# The scratch git repo has an empty index so the hook cannot lint staged Go
# files from a concurrent operator. The hook cases stage a tiny .go file and
# copy internal/scripts/golangci-lint-bin and file-length-config.sh into the
# scratch repo, because the hook reaches them through its own REPO_ROOT. A
# golangci-lint may already be on the operator's PATH, so every directory holding
# one is replaced in the fixture PATH by a scratch shim directory that symlinks
# everything else from it but NOT golangci-lint: the `none-skip` case needs a PATH
# with genuinely NO linter, not a machine-dependent one, yet `go` (which shares a
# directory with the linter on Homebrew) must stay resolvable for `go vet`. Scrub
# inherited Git hook environment vars for both init and invocation so git
# really uses that scratch repo.
# Package selection is part of the hook contract too; its focused selftest
# uses staged-path shims and never changes the operator's index.
.PHONY: verify-pre-commit-packages-selftest
verify-pre-commit-packages-selftest:
	@bash internal/scripts/pre-commit-packages-selftest "$(GOLANGCI_LINT_VERSION)"

# verify-hook-gofmt-selftest proves BOTH version-controlled hooks run the shared
# pinned gofmt guard over their own file sets (staged for pre-commit, outgoing
# commits for pre-push) and refuse drift. The fixture repo carries the real pin
# and runs the real gofmt; unrelated hook checks are stubbed. See
# internal/scripts/hook-gofmt-selftest.
.PHONY: verify-hook-gofmt-selftest
verify-hook-gofmt-selftest:
	@internal/scripts/hook-gofmt-selftest

# As in the schema selftest, resolve bash before filtering out linter directories.
# Stock bash compatibility is checked separately by the package selftest above.
verify-golangci-lint-version-selftest: verify-pre-commit-packages-selftest
	@set -eu; \
	scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_golangci_pin_selftest.XXXXXX")"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	repo_root="$$(pwd)"; \
	hook_bash="$$(command -v bash)"; \
	hook="$$repo_root/.githooks/pre-commit"; \
	mkdir -p "$$scratchdir/bin" "$$scratchdir/repo"; \
	env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git init -q "$$scratchdir/repo"; \
	printf '%s\n' '#!/bin/sh' \
		'case "$$*" in' \
		'  "--no-print-directory -s print-golangci-lint-version")' \
		'    printf "%s" "$$SELFTEST_PIN"; exit "$$SELFTEST_LOOKUP_RC" ;;' \
		'  lint-comment-id-leak) exit 0 ;;' \
		'  *) echo "unexpected make invocation: $$*" >&2; exit 99 ;;' \
		'esac' > "$$scratchdir/bin/make"; \
	chmod +x "$$scratchdir/bin/make"; \
	clean_path=""; \
	clean_root="$$scratchdir/clean-path"; \
	mkdir -p "$$clean_root"; \
	clean_i=0; \
	old_ifs="$$IFS"; IFS=':'; \
	for d in $$PATH; do \
		if [ ! -x "$$d/golangci-lint" ]; then \
			clean_path="$$clean_path:$$d"; \
			continue; \
		fi; \
		d_abs="$$(cd "$$d" 2>/dev/null && pwd -P)" || d_abs=""; \
		shim="$$clean_root/$$clean_i"; clean_i=$$((clean_i + 1)); \
		mkdir -p "$$shim"; \
		if [ -n "$$d_abs" ]; then \
			for entry in "$$d_abs"/*; do \
				[ -e "$$entry" ] || continue; \
				entry_name="$${entry##*/}"; \
				if [ "$$entry_name" != golangci-lint ]; then \
					ln -s "$$entry" "$$shim/$$entry_name"; \
				fi; \
			done; \
		fi; \
		clean_path="$$clean_path:$$shim"; \
	done; \
	IFS="$$old_ifs"; \
	clean_path="$$(printf '%s' "$$clean_path" | sed 's/^://')"; \
	pin="$(GOLANGCI_LINT_VERSION)"; \
	pin_num="$${pin#v}"; \
	ver="$$pin_num"; \
	run_case() { \
		name="$$1"; case_pin="$$2"; lookup_rc="$$3"; want_rc="$$4"; message="$$5"; \
		rc=0; \
		(cd "$$scratchdir/repo" && env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE \
			PATH="$$scratchdir/bin:$$PATH" SELFTEST_PIN="$$case_pin" SELFTEST_LOOKUP_RC="$$lookup_rc" \
			"$$hook_bash" "$$hook") > "$$scratchdir/stdout" 2> "$$scratchdir/stderr" || rc=$$?; \
		if [ "$$rc" -ne "$$want_rc" ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: case '$$name': expected rc $$want_rc got $$rc"; \
			cat "$$scratchdir/stderr"; exit 1; \
		fi; \
		if [ "$$want_rc" -ne 0 ]; then \
			if ! grep -Fxq "$$message" "$$scratchdir/stderr"; then \
				echo "ERROR: verify-golangci-lint-version-selftest: case '$$name': missing refusal: $$message"; \
				cat "$$scratchdir/stderr"; exit 1; \
			fi; \
		elif grep -Eq 'ERROR: (cannot read|invalid) golangci-lint pin from Makefile' "$$scratchdir/stderr"; then \
			echo "ERROR: verify-golangci-lint-version-selftest: case '$$name': unexpected refusal"; \
			cat "$$scratchdir/stderr"; exit 1; \
		fi; \
		echo "verify-golangci-lint-version-selftest: case '$$name': OK (rc=$$rc)"; \
		cat "$$scratchdir/stderr"; \
	}; \
	write_fake() { \
		path="$$1"; fake_ver="$$2"; tag="$$3"; \
		mkdir -p "$$(dirname "$$path")"; \
		printf '%s\n' \
			'#!/bin/sh' \
			'ver="'"$$fake_ver"'"' \
			'tag="'"$$tag"'"' \
			'echo "golangci-lint has version $$ver built with go1.24.4 (fake)"' \
			'case "$$1" in' \
			'  config|run) echo "$$tag ran: $$*" >> "$$LOG"; exit 0 ;;' \
			'esac' \
			'exit 0' > "$$path"; \
		chmod +x "$$path"; \
	}; \
	sha_of() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$$1"; else shasum -a 256 "$$1"; fi | awk '{ print $$1 }'; }; \
	recorded_sum="$$(awk -v p="$$pin" '$$1 == p && NF == 2 { print $$2 }' "$$repo_root/internal/scripts/golangci-lint.sum")"; \
	build_go="$$(sed -n 's/^toolchain //p' "$$repo_root/go.work")"; \
	place_verified() { \
		vcache="$$1"; vver="$$2"; vtag="$$3"; \
		vdir="$$(XDG_CACHE_HOME="$$vcache" "$$repo_root/internal/scripts/golangci-lint-bin" dir "$$pin")"; \
		write_fake "$$vdir/golangci-lint" "$$vver" "$$vtag"; \
		printf 'module_sum=%s\nbinary_sha256=%s\ngo_version=%s\n' "$$recorded_sum" "$$(sha_of "$$vdir/golangci-lint")" "$$build_go" > "$$vdir/golangci-lint.receipt"; \
	}; \
	run_hook_case() { \
		name="$$1"; mode="$$2"; want_rc="$$3"; message="$$4"; \
		hrepo="$$scratchdir/hookrepo-$$name"; cache="$$scratchdir/cache-$$name"; \
		pathbin="$$scratchdir/pathbin-$$name"; log="$$scratchdir/runlog-$$name"; \
		mkdir -p "$$hrepo" "$$cache" "$$pathbin" "$$hrepo/internal/scripts"; \
		env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git init -q "$$hrepo"; \
		printf 'module scratch\n\ngo 1.21\n' > "$$hrepo/go.mod"; \
		printf 'package main\n\nfunc main() {}\n' > "$$hrepo/main.go"; \
		cp "$$repo_root/internal/scripts/golangci-lint-bin" "$$hrepo/internal/scripts/golangci-lint-bin"; \
		cp "$$repo_root/internal/scripts/golangci-lint.sum" "$$hrepo/internal/scripts/golangci-lint.sum"; \
		cp "$$repo_root/internal/scripts/file-length-config.sh" "$$hrepo/internal/scripts/file-length-config.sh"; \
		cp "$$repo_root/internal/scripts/golangci-config-verify" "$$hrepo/internal/scripts/golangci-config-verify"; \
		printf '%s\n' '#!/bin/sh' 'exit 0' > "$$hrepo/internal/scripts/lint-gofmt"; \
		chmod +x "$$hrepo/internal/scripts/lint-gofmt"; \
		env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$$hrepo" add go.mod main.go; \
		: > "$$log"; \
		pin_num="$${pin#v}"; \
		ver="$$pin_num"; \
		if [ "$$mode" != none-skip ]; then \
			write_fake "$$pathbin/golangci-lint" '1.0.0' 'PATH'; \
		fi; \
		if [ "$$mode" = versioned ]; then \
			place_verified "$$cache" "$$ver" 'VERSIONED'; \
		fi; \
		if [ "$$mode" = resolve-fails ]; then \
			printf '%s\n' '#!/bin/sh' 'exit 2' > "$$hrepo/internal/scripts/golangci-lint-bin"; \
			chmod +x "$$hrepo/internal/scripts/golangci-lint-bin"; \
		fi; \
		if [ "$$mode" = no-helper ]; then \
			rm -f "$$hrepo/internal/scripts/golangci-lint-bin"; \
		fi; \
		rc=0; \
		(cd "$$hrepo" && env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE \
			PATH="$$scratchdir/bin:$$pathbin:$$clean_path" XDG_CACHE_HOME="$$cache" \
			SELFTEST_PIN="$$pin" SELFTEST_LOOKUP_RC='0' LOG="$$log" \
			"$$hook_bash" "$$hook") > "$$scratchdir/stdout" 2> "$$scratchdir/stderr" || rc=$$?; \
		if [ "$$rc" -ne "$$want_rc" ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: hook case '$$name': expected rc $$want_rc got $$rc"; \
			cat "$$scratchdir/stderr"; exit 1; \
		fi; \
		if [ "$$want_rc" -ne 0 ]; then \
			if ! cat "$$scratchdir/stdout" "$$scratchdir/stderr" | grep -Fxq "$$message"; then \
				echo "ERROR: verify-golangci-lint-version-selftest: hook case '$$name': missing refusal: $$message"; \
				cat "$$scratchdir/stdout" "$$scratchdir/stderr"; exit 1; \
			fi; \
		elif [ -n "$$message" ]; then \
			if ! cat "$$scratchdir/stdout" "$$scratchdir/stderr" | grep -Fxq "$$message"; then \
				echo "ERROR: verify-golangci-lint-version-selftest: hook case '$$name': expected skip message: $$message"; \
				cat "$$scratchdir/stdout" "$$scratchdir/stderr"; exit 1; \
			fi; \
		fi; \
		if grep -q '^PATH ran' "$$log"; then \
			echo "ERROR: verify-golangci-lint-version-selftest: hook case '$$name': an ambient PATH binary ran"; \
			cat "$$log"; exit 1; \
		fi; \
		if [ "$$mode" = versioned ]; then \
			if ! grep -q 'VERSIONED ran' "$$log"; then \
				echo "ERROR: verify-golangci-lint-version-selftest: hook case '$$name': the versioned binary never ran config/run"; \
				cat "$$log"; cat "$$scratchdir/stderr"; exit 1; \
			fi; \
			if grep -q '^PATH ran' "$$log"; then \
				echo "ERROR: verify-golangci-lint-version-selftest: hook case '$$name': the WRONG PATH binary ran"; \
				cat "$$log"; exit 1; \
			fi; \
		fi; \
		echo "verify-golangci-lint-version-selftest: hook case '$$name': OK (rc=$$rc)"; \
	}; \
	run_install_case() { \
		name="$$1"; case_pin="$$2"; \
		cache="$$scratchdir/install-cache-$$name"; home="$$scratchdir/install-home-$$name"; \
		mkdir -p "$$cache" "$$home"; \
		rc=0; \
		env XDG_CACHE_HOME="$$cache" HOME="$$home" \
			$(MAKE) -C "$$repo_root" install-golangci-lint GOLANGCI_LINT_VERSION="$$case_pin" \
			> "$$scratchdir/stdout" 2> "$$scratchdir/stderr" || rc=$$?; \
		if [ "$$rc" -eq 0 ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: install case '$$name': expected non-zero rc, got 0"; \
			cat "$$scratchdir/stdout"; exit 1; \
		fi; \
		if ! grep -Fq 'golangci-lint pin' "$$scratchdir/stderr"; then \
			echo "ERROR: verify-golangci-lint-version-selftest: install case '$$name': refusal did not name the pin"; \
			cat "$$scratchdir/stderr"; exit 1; \
		fi; \
		created="$$(find "$$cache" -maxdepth 2 -name 'golangci-lint-*' | wc -l | tr -d ' ')"; \
		if [ "$$created" -ne 0 ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: install case '$$name': created $$created golangci-lint-* dir(s) despite a bad pin"; \
			find "$$cache" -maxdepth 2; exit 1; \
		fi; \
		home_bin="$$(find "$$home" -name 'golangci-lint' -type f 2>/dev/null | wc -l | tr -d ' ')"; \
		if [ "$$home_bin" -ne 0 ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: install case '$$name': wrote a golangci-lint into HOME ($$home)"; \
			find "$$home" -name 'golangci-lint'; exit 1; \
		fi; \
		echo "verify-golangci-lint-version-selftest: install case '$$name': OK (rc=$$rc, no dir created)"; \
	}; \
	run_install_ok_case() { \
		cache="$$scratchdir/install-ok-cache"; home="$$scratchdir/install-ok-home"; \
		tmpbin="$$scratchdir/install-ok-bin"; \
		mkdir -p "$$cache" "$$home" "$$tmpbin"; \
		printf '%s\n' '#!/bin/sh' \
			'if [ "$$1" = mod ]; then printf "{\"Sum\": \"%s\"}\n" "'"$$recorded_sum"'"; exit 0; fi' \
			'if [ "$$1" = version ]; then printf "%s: %s\n" "$$2" "'"$$build_go"'"; exit 0; fi' \
			'if [ -n "$${GOBIN:-}" ]; then d="$$GOBIN"; else d="$$HOME/go/bin"; fi' \
			'mkdir -p "$$d"' \
			'printf "#!/bin/sh\\necho golangci-lint has version '"$$ver"'\\n" > "$$d/golangci-lint"' \
			'chmod +x "$$d/golangci-lint"' > "$$tmpbin/go"; \
		chmod +x "$$tmpbin/go"; \
		rc=0; \
		env XDG_CACHE_HOME="$$cache" HOME="$$home" PATH="$$tmpbin:$$clean_path" \
			$(MAKE) -C "$$repo_root" -s install-golangci-lint GOLANGCI_LINT_VERSION="$$pin" \
			> "$$scratchdir/stdout" 2> "$$scratchdir/stderr" || rc=$$?; \
		if [ "$$rc" -ne 0 ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: install-ok case: expected rc 0 got $$rc"; \
			cat "$$scratchdir/stdout" "$$scratchdir/stderr"; exit 1; \
		fi; \
		okdir="$$(XDG_CACHE_HOME="$$cache" "$$repo_root/internal/scripts/golangci-lint-bin" dir "$$pin")"; \
		if [ ! -x "$$okdir/golangci-lint" ] || [ ! -f "$$okdir/golangci-lint.receipt" ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: install-ok case: no binary and receipt at the checksum-keyed dir"; \
			find "$$cache"; exit 1; \
		fi; \
		home_bin="$$(find "$$home" -name 'golangci-lint' -type f 2>/dev/null | wc -l | tr -d ' ')"; \
		if [ "$$home_bin" -ne 0 ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: install-ok case: GOBIN was not the versioned dir (wrote into HOME)"; \
			find "$$home" -name 'golangci-lint'; exit 1; \
		fi; \
		echo "verify-golangci-lint-version-selftest: install-ok case: OK (installed to the versioned dir, nothing in HOME)"; \
	}; \
	run_make_resolve_case() { \
		name="$$1"; mode="$$2"; want_ok="$$3"; message="$$4"; \
		cache="$$scratchdir/resolve-cache-$$name"; pathbin="$$scratchdir/resolve-pathbin-$$name"; \
		mk_dir="$$scratchdir/resolve-moddir-$$name"; \
		mkdir -p "$$cache" "$$pathbin" "$$mk_dir"; \
		if [ "$$mode" != no-binary ] && [ "$$mode" != invalid-pin ]; then \
			write_fake "$$pathbin/golangci-lint" '1.0.0' 'PATH'; \
		fi; \
		if [ "$$mode" = versioned ] || [ "$$mode" = tampered ]; then \
			place_verified "$$cache" "$$ver" 'VERSIONED'; \
		fi; \
		if [ "$$mode" = tampered ]; then \
			write_fake "$$(XDG_CACHE_HOME="$$cache" "$$repo_root/internal/scripts/golangci-lint-bin" dir "$$pin")/golangci-lint" "$$ver" 'TAMPERED'; \
		fi; \
		rc=0; \
		if [ "$$mode" = invalid-pin ]; then \
			env XDG_CACHE_HOME="$$cache" PATH="$$pathbin:$$clean_path" \
				$(MAKE) -C "$$repo_root" -s verify-golangci-lint-version GOLANGCI_LINT_VERSION=x \
				> "$$scratchdir/stdout" 2> "$$scratchdir/stderr" || rc=$$?; \
		else \
			env XDG_CACHE_HOME="$$cache" PATH="$$pathbin:$$clean_path" \
				$(MAKE) -C "$$repo_root" -s verify-golangci-lint-version \
				> "$$scratchdir/stdout" 2> "$$scratchdir/stderr" || rc=$$?; \
		fi; \
		if [ "$$want_ok" -eq 1 ] && [ "$$rc" -ne 0 ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: make-resolve case '$$name': expected rc 0 got $$rc"; \
			cat "$$scratchdir/stdout" "$$scratchdir/stderr"; exit 1; \
		fi; \
		if [ "$$want_ok" -eq 0 ] && [ "$$rc" -eq 0 ]; then \
			echo "ERROR: verify-golangci-lint-version-selftest: make-resolve case '$$name': expected non-zero rc, got 0"; \
			cat "$$scratchdir/stdout"; exit 1; \
		fi; \
		if [ "$$want_ok" -eq 0 ] && ! cat "$$scratchdir/stdout" "$$scratchdir/stderr" | grep -Fq "$$message"; then \
			echo "ERROR: verify-golangci-lint-version-selftest: make-resolve case '$$name': missing message: $$message"; \
			cat "$$scratchdir/stdout" "$$scratchdir/stderr"; exit 1; \
		fi; \
		if [ "$$mode" = invalid-pin ]; then \
			if cat "$$scratchdir/stdout" "$$scratchdir/stderr" | grep -Fq 'golangci-lint not found in the pinned install dir'; then \
				echo "ERROR: verify-golangci-lint-version-selftest: make-resolve case '$$name': an invalid pin was reported as 'not found'"; \
				cat "$$scratchdir/stdout" "$$scratchdir/stderr"; exit 1; \
			fi; \
		fi; \
		echo "verify-golangci-lint-version-selftest: make-resolve case '$$name': OK (rc=$$rc)"; \
	}; \
	run_case 'lookup fails' '' 2 1 \
		"ERROR: cannot read golangci-lint pin from Makefile (print-golangci-lint-version)."; \
	run_case 'malformed pin' '9.9.9' 0 1 \
		"ERROR: invalid golangci-lint pin from Makefile: '9.9.9' (expected vMAJOR.MINOR.PATCH)."; \
	run_case 'recipe missing/empty pin' '' 0 1 \
		"ERROR: invalid golangci-lint pin from Makefile: 'empty' (expected vMAJOR.MINOR.PATCH)."; \
	run_case 'valid pin' 'v9.9.9' 0 0 ''; \
	run_hook_case 'the verified pinned install is used, not a PATH binary' versioned 0 ''; \
	run_hook_case 'a PATH binary with no pinned install is never used (skips)' none 0 \
		"golangci-lint not found in the pinned install dir; skipping (install $$pin)."; \
	run_hook_case 'no binary anywhere skips (ADR 0006)' none-skip 0 \
		"golangci-lint not found in the pinned install dir; skipping (install $$pin)."; \
	run_hook_case 'resolve exit 2 refuses (fail closed)' resolve-fails 1 \
		"ERROR: internal/scripts/golangci-lint-bin resolve failed (exit 2); cannot evaluate the pinned golangci-lint; refusing."; \
	run_hook_case 'helper missing refuses (fail closed)' no-helper 1 \
		"ERROR: internal/scripts/golangci-lint-bin resolve failed (exit 127); cannot evaluate the pinned golangci-lint; refusing."; \
	run_install_case 'empty pin' ''; \
	run_install_case 'malformed pin' '9.9.9'; \
	run_install_ok_case; \
	run_make_resolve_case 'the verified pinned install through make' versioned 1 ''; \
	run_make_resolve_case 'a PATH binary with no pinned install is refused through make' none 0 \
		"ERROR: golangci-lint not found in the pinned install dir."; \
	run_make_resolve_case 'a tampered pinned install is refused through make' tampered 0 \
		"does not match its install receipt"; \
	run_make_resolve_case 'no binary anywhere makes verify refuse' no-binary 0 \
		"ERROR: golangci-lint not found in the pinned install dir."; \
	run_make_resolve_case 'invalid pin override reports the helper refusal' invalid-pin 0 \
		"invalid golangci-lint pin"; \
	echo "verify-golangci-lint-version-selftest: OK (hook pin lookup fails closed; versioned-first resolution proves the hook and the make target; install refuses bad pins without creating a directory)"

# lint golangci-lints every module in go.work's `use` block, INCLUDING the root
# module. Root belongs here even though check-modules skips it: this is the only
# whole-tree `golangci-lint run ./...` in the repo. The pre-commit hook is not a
# substitute — it lints only NEW issues in staged packages rooted at the repo
# root, so it neither covers core/ nor lifts the root's existing findings. The
# module list was hand-copied until the lint-module-list change; it is now read from
# go.work via the shared internal/scripts/go-work-modules (the same mechanism
# check-modules uses), so a fourth workspace module is linted without editing
# this target. check-modules deliberately differs — see its comment.
#
# The module list is captured into a variable rather than expanded inside the
# `for` header: a command substitution's failure in a for-loop word list can be
# swallowed, and a silently-empty list is the exact fail-open this target must
# not carry. Under `set -e` the assignment aborts on the helper's exit 2.
lint: verify-golangci-lint-config | check-build-toolchain
	@set -eu; \
	$(RESOLVE_GOLANGCI_LINT); \
	workdir="$$(cd "$$(dirname "$$(go env GOWORK)")" && pwd -P)"; \
	mods="$$(internal/scripts/go-work-modules)"; \
	failed=0; \
	for mod in $$mods; do \
		echo "==> golangci-lint run ./... in $$mod"; \
		case "$$mod" in /*) dir="$$mod" ;; *) dir="$$workdir/$$mod" ;; esac; \
		( cd "$$dir" && "$$bin" run ./... ) || failed=1; \
	done; \
	exit $$failed

# go-work-modules-selftest proves the shared enumerator fails closed. The arms
# invoke the SCRIPT DIRECTLY: make flattens every recipe failure to exit 2, so
# the 0/2 contract is unobservable through a make target (the same reason
# verify-module-selfcontained-selftest runs its built binary). Arm 1 asserts rc 0
# plus structural properties, never a literal module list — a hand-copied list in
# the test would be the very defect this change removes. Arm 2 forces a
# zero-module go.work; arm 3 forces no workspace at all.
go-work-modules-selftest: | check-build-toolchain
	@set -eu; \
	scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_go_work_modules_selftest.XXXXXX")"; \
	scratchdir="$$(cd "$$scratchdir" && pwd -P)"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	full_rc=0; full="$$(internal/scripts/go-work-modules)" || full_rc=$$?; \
	if [ "$$full_rc" -ne 0 ]; then echo "ERROR: go-work-modules-selftest: arm 1: full list rc=$$full_rc, want 0."; exit 1; fi; \
	if [ -z "$$full" ]; then echo "ERROR: go-work-modules-selftest: arm 1: full list is empty."; exit 1; fi; \
	if ! printf '%s\n' "$$full" | grep -Fxq '.'; then \
		echo "ERROR: go-work-modules-selftest: arm 1: full list does not contain the root module '.'."; exit 1; fi; \
	skipped_rc=0; skipped="$$(internal/scripts/go-work-modules --skip-root)" || skipped_rc=$$?; \
	if [ "$$skipped_rc" -ne 0 ]; then echo "ERROR: go-work-modules-selftest: arm 1: --skip-root rc=$$skipped_rc, want 0."; exit 1; fi; \
	expected="$$(printf '%s\n' "$$full" | grep -Fvx '.')"; \
	if [ "$$skipped" != "$$expected" ]; then \
		echo "ERROR: go-work-modules-selftest: arm 1: --skip-root output differs from the full list minus '.'."; \
		echo "  full:      $$full"; echo "  skip-root: $$skipped"; exit 1; fi; \
	printf 'go 1.24.0\n' > "$$scratchdir/empty.work"; \
	arm2_rc=0; arm2_out="$$(GOWORK="$$scratchdir/empty.work" internal/scripts/go-work-modules 2>&1)" || arm2_rc=$$?; \
	if [ "$$arm2_rc" -ne 2 ]; then \
		echo "ERROR: go-work-modules-selftest: arm 2: zero-module go.work rc=$$arm2_rc, want exactly 2 (a 0 means it silently linted nothing)."; exit 1; fi; \
	if ! printf '%s\n' "$$arm2_out" | grep -Fq 'no module in its use block'; then \
		echo "ERROR: go-work-modules-selftest: arm 2: refusal did not name the zero-module cause: $$arm2_out"; exit 1; fi; \
	arm3_rc=0; arm3_out="$$(GOWORK=off internal/scripts/go-work-modules 2>&1)" || arm3_rc=$$?; \
	if [ "$$arm3_rc" -ne 2 ]; then \
		echo "ERROR: go-work-modules-selftest: arm 3: GOWORK=off rc=$$arm3_rc, want exactly 2."; exit 1; fi; \
	if ! printf '%s\n' "$$arm3_out" | grep -Fq 'no active go.work workspace'; then \
		echo "ERROR: go-work-modules-selftest: arm 3: refusal did not name the missing workspace: $$arm3_out"; exit 1; fi; \
	printf 'this is not a go.work directive\n' > "$$scratchdir/malformed.work"; \
	arm4_rc=0; arm4_out="$$(GOWORK="$$scratchdir/malformed.work" internal/scripts/go-work-modules 2>&1)" || arm4_rc=$$?; \
	if [ "$$arm4_rc" -ne 2 ]; then \
		echo "ERROR: go-work-modules-selftest: arm 4: malformed go.work rc=$$arm4_rc, want exactly 2 (a parse failure is 'could not evaluate', never a finding)."; exit 1; fi; \
	if ! printf '%s\n' "$$arm4_out" | grep -Fq 'could not read the use block'; then \
		echo "ERROR: go-work-modules-selftest: arm 4: refusal did not name the parse failure: $$arm4_out"; exit 1; fi; \
	echo "go-work-modules-selftest: OK (arm 1 rc 0, root present, --skip-root = full minus root; arm 2 zero-module go.work refused with exit 2; arm 3 GOWORK=off refused with exit 2; arm 4 malformed go.work refused with exit 2)"

# lint-lifecycle-parity REMOVED in v9.1 A3 — host internal/storage/sqlite/
# was deleted, so the plugin sqlite is the only implementation. The parity
# script compared host vs plugin updateTaskRow/batchUpdateTasks/
# validateTaskLifecycleState/claimTask bodies — with only one implementation
# remaining, the guard is structurally a no-op. If a second SQLite
# implementation is ever introduced, restore from git history.

# lint-core-purity runs the guards that prevent SDLC/LLM/plugin-domain
# language from re-leaking into the generic host packages. See
# CONTRIBUTING.md "Core domain neutrality" for the rationale and the
# allowlist marker syntax.
lint-core-purity:
	internal/scripts/lint-core-purity-imports
	go run ./tools/lint-core-purity

# lint-core-purity-host-test-report inventories host test imports from
# weft-local. Findings are informational, and the target fails if the scan
# cannot run. Since the R3 G4 enforce flip the same scan runs as a hard gate
# inside the default enforce mode of lint-core-purity above, so this report
# must print nothing on a clean tree.
lint-core-purity-host-test-report:
	go run ./tools/lint-core-purity -mode=host-test-report

# lint-core-purity-host-test-selftest proves the host-test enforce gate
# actually fires: a seeded _test.go importing plugins/weft-local must make
# enforce mode exit non-zero, and the committed host test tree must scan
# clean. A gate that always returns OK is no gate at all — same lesson as
# the other lint selftests.
lint-core-purity-host-test-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-core-purity -run '^TestHostTestEnforce_'

# inventory-domain-imports prints a deterministic JSON inventory of
# remaining production imports from generic host packages (and from
# internal/service, internal/cli, internal/mcp) into domain packages
# or weft-local plugin packages. It is INFORMATIONAL — it never exits
# non-zero on the presence of an import. The gating job belongs to
# lint-core-purity (the hard gate) and to the pending purity tests
# (lint-pending-purity below); this target only reports the residual
# coupling surface those gates govern.
inventory-domain-imports:
	@go run ./tools/domain-import-inventory -summary

# lint-pending-purity runs the pending-fail purity gate for
# internal/service and internal/cli. Unlike lint-core-purity (the hard
# gate, zero tolerance), this target is the per-release tightening
# surface: it allows the imports currently enumerated in
# tools/lint-core-purity/testdata/allowlist-internal-{service,cli}.txt
# and fails the build only when a NEW weft-local/domain import appears
# outside the allowlist (or when a STALE allowlist entry no longer
# matches a real import). See pending_test.go for the contract.
#
# PROOF TIER: B (unit-level). Its Go tests ARE this target's implementation, and
# TestPending_GateCatchesNewOffendingImport stages a synthetic offending tree and
# asserts detection. What no test does is watch the TARGET refuse as `make` runs
# it, so the target's own wiring is unproven: `go test -run '<pattern matching
# nothing>'` exits 0 with "no tests to run", so a regression that made the -run
# pattern select zero tests would pass silently.
lint-pending-purity:
	go test -timeout=$(GO_TEST_TIMEOUT) ./tools/lint-core-purity -run '^TestPending_'

# lint-wire-payload-shape is the v7.6 structural fix for the recurring
# wire-shape drift class. Producers that hand-
# roll a provider payload (via map[string]any or a local struct) can
# emit byte-different outputs for logically-identical inputs, defeating
# the v7.5 source_sha cross-process equivalence guarantee. The guard
# requires every producer in internal/cli/, internal/plugin/, and
# plugins/weft-local/gates/code/ to route through the plugin-owned builder.
#
lint-wire-payload-shape:
	cd tools/lint-wire-payload-shape && go run . -root $(abspath .)

# lint-wire-payload-shape-selftest proves the guard above actually fires
# on a known offender pattern. A guard that always returns OK is no guard
# at all — same lesson as the v6.10.x silent-fallback bug.
lint-wire-payload-shape-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_wireshape_selftest.XXXXXX")"; \
	offender="$$scratchdir/_wireshape_selftest_offender.go"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	printf '%s\n' '// Code generated by lint-wire-payload-shape-selftest. DO NOT EDIT.' \
		'//go:build selftest_only_never_built' '// +build selftest_only_never_built' \
		'package cli' \
		'import "encoding/json"' \
		'func _wireshapeSelftestOffender() ([]byte, error) {' \
		'	payload := map[string]any{' \
		'		"file_path":    "foo.go",' \
		'		"file_content": "package foo",' \
		'		"context":      "test",' \
		'	}' \
		'	return json.Marshal(payload)' \
		'}' \
		> "$$offender"; \
	if LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES="$$offender" $$MAKE_FOR_SHELL --no-print-directory lint-wire-payload-shape > /dev/null 2>&1; then \
		echo "ERROR: lint-wire-payload-shape-selftest: guard did NOT fire on intentional offender."; \
		echo "       The lint target above is broken — it must reject map[string]any{file_path, file_content, ...} in internal/cli/."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	clean_out="$$($$MAKE_FOR_SHELL --no-print-directory lint-wire-payload-shape 2>&1)"; clean_rc=$$?; \
	if [ "$$clean_rc" -ne 0 ]; then \
		echo "ERROR: lint-wire-payload-shape-selftest: positive control: guard exit = $$clean_rc on the clean tree, want 0."; \
		printf '%s\n' "$$clean_out"; exit 1; \
	fi; \
	if ! printf '%s\n' "$$clean_out" | grep -Eq '^lint-wire-payload-shape: OK \([1-9][0-9]* files scanned across [1-9][0-9]* contract\(s\)\)$$'; then \
		echo "ERROR: lint-wire-payload-shape-selftest: positive control: success line does not state a non-zero scanned-file and contract count."; \
		printf '%s\n' "$$clean_out"; exit 1; \
	fi; \
	echo "lint-wire-payload-shape-selftest: OK (guard correctly rejected hand-rolled map[string]any project_data; clean tree passes with a counted success line)"

# lint-wire-payload-shape-name-selftest proves the name-suffix rule fires
# on a local *ProjectData struct.
lint-wire-payload-shape-name-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_wireshape_name_selftest.XXXXXX")"; \
	offender="$$scratchdir/_wireshape_name_selftest_offender.go"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	printf '%s\n' '// Code generated by lint-wire-payload-shape-name-selftest. DO NOT EDIT.' \
		'//go:build selftest_only_never_built' '// +build selftest_only_never_built' \
		'package cli' \
		'type wireshapeSelftestProjectData struct {' \
		'	Foo string `json:"foo"`' \
		'}' \
		'var _ = wireshapeSelftestProjectData{}' \
		> "$$offender"; \
	if LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES="$$offender" $$MAKE_FOR_SHELL --no-print-directory lint-wire-payload-shape > /dev/null 2>&1; then \
		echo "ERROR: lint-wire-payload-shape-name-selftest: guard did NOT fire on intentional offender."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	echo "lint-wire-payload-shape-name-selftest: OK (guard correctly rejected hand-rolled *ProjectData type)"

# lint-wire-payload-shape-usage-selftest proves the v7.7 spike-added
# ReviewUsage contract (registry.go) fires on a hand-rolled local mirror
# of the SSEUsagePayload / pluginreview.Usage shape. Without this
# selftest the registry generalization could regress into "single-shape
# guard with dead code" — exactly the v6.10.x silent-fallback class.
# See the spike design rationale.
lint-wire-payload-shape-usage-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_wireshape_usage_selftest.XXXXXX")"; \
	offender="$$scratchdir/_wireshape_usage_selftest_offender.go"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	printf '%s\n' '// Code generated by lint-wire-payload-shape-usage-selftest. DO NOT EDIT.' \
		'//go:build selftest_only_never_built' '// +build selftest_only_never_built' \
		'package cli' \
		'type wireshapeSelftestUsageOffender struct {' \
		'	PromptTokens     int     `json:"prompt_tokens"`' \
		'	CompletionTokens int     `json:"completion_tokens"`' \
		'	TotalTokens      int     `json:"total_tokens"`' \
		'}' \
		'var _ = wireshapeSelftestUsageOffender{}' \
		> "$$offender"; \
	if LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES="$$offender" $$MAKE_FOR_SHELL --no-print-directory lint-wire-payload-shape > /dev/null 2>&1; then \
		echo "ERROR: lint-wire-payload-shape-usage-selftest: guard did NOT fire on intentional offender."; \
		echo "       The ReviewUsage contract in tools/lint-wire-payload-shape/registry.go is broken — it must reject local structs with {prompt_tokens, completion_tokens, total_tokens} JSON tags outside plugins/weft-local/internal/review/."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	echo "lint-wire-payload-shape-usage-selftest: OK (guard correctly rejected hand-rolled ReviewUsage mirror)"

# lint-wire-payload-shape-violation-selftest proves the NeutralViolation
# contract (R3 B1) fires on a hand-rolled violation mirror in a scanned dir.
lint-wire-payload-shape-violation-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_wireshape_violation_selftest.XXXXXX")"; \
	offender="$$scratchdir/_wireshape_violation_selftest_offender.go"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	printf '%s\n' '// Code generated by lint-wire-payload-shape-violation-selftest. DO NOT EDIT.' \
		'//go:build selftest_only_never_built' '// +build selftest_only_never_built' \
		'package cli' \
		'type wireshapeSelftestViolationOffender struct {' \
		'	Type        string `json:"type"`' \
		'	Description string `json:"description"`' \
		'	Severity    string `json:"severity"`' \
		'}' \
		'var _ = wireshapeSelftestViolationOffender{}' \
		> "$$offender"; \
	if LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES="$$offender" $$MAKE_FOR_SHELL --no-print-directory lint-wire-payload-shape > /dev/null 2>&1; then \
		echo "ERROR: lint-wire-payload-shape-violation-selftest: guard did NOT fire on intentional offender."; \
		echo "       The NeutralViolation contract in tools/lint-wire-payload-shape/registry.go is broken — it must reject local structs with {type, description, severity} JSON tags in internal/cli, internal/pluginruntime, and plugins/weft-local/pluginserver."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	echo "lint-wire-payload-shape-violation-selftest: OK (guard correctly rejected hand-rolled NeutralViolation mirror)"

# lint-wire-payload-shape-protocolerror-selftest proves the ProtocolError
# contract (R3 B5) fires on a hand-rolled protocol error mirror in a scanned dir.
lint-wire-payload-shape-protocolerror-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_wireshape_protocolerror_selftest.XXXXXX")"; \
	offender="$$scratchdir/_wireshape_protocolerror_selftest_offender.go"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	printf '%s\n' '// Code generated by lint-wire-payload-shape-protocolerror-selftest. DO NOT EDIT.' \
		'//go:build selftest_only_never_built' '// +build selftest_only_never_built' \
		'package cli' \
		'type wireshapeSelftestProtocolErrorOffender struct {' \
		'	Code    string         `json:"code"`' \
		'	Message string         `json:"message"`' \
		'	Details map[string]any `json:"details,omitempty"`' \
		'}' \
		'var _ = wireshapeSelftestProtocolErrorOffender{}' \
		> "$$offender"; \
	if LINT_WIRE_PAYLOAD_SHAPE_EXTRA_FILES="$$offender" $$MAKE_FOR_SHELL --no-print-directory lint-wire-payload-shape > /dev/null 2>&1; then \
		echo "ERROR: lint-wire-payload-shape-protocolerror-selftest: guard did NOT fire on intentional offender."; \
		echo "       The ProtocolError contract in tools/lint-wire-payload-shape/registry.go is broken — it must reject local structs with {code, message, details} JSON tags outside core/plugin/transport."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	echo "lint-wire-payload-shape-protocolerror-selftest: OK (guard correctly rejected hand-rolled ProtocolError mirror)"

# A Darwin gate host never compiles Linux-tagged files without cross-compilation.
.PHONY: verify-linux-crosscompile verify-linux-crosscompile-selftest
LINUX_CROSSCOMPILE_PKGS ?= ./core/execproc ./internal/procidentity
LINUX_CROSSCOMPILE_DIR ?= .
verify-linux-crosscompile:
	cd "$(LINUX_CROSSCOMPILE_DIR)" && "$(CURDIR)/internal/scripts/verify-linux-crosscompile" $(LINUX_CROSSCOMPILE_PKGS)

# The noescape directive error survives vet and isolates the test-compile leg.
verify-linux-crosscompile-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_linux_crosscompile_selftest.XXXXXX")" || exit 1; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT; trap 'exit 1' INT TERM; \
	printf '%s\n' 'module crossfixture' '' 'go 1.24' > "$$scratchdir/go.mod" || exit 1; \
	printf '%s\n' 'package crossfixture' > "$$scratchdir/fixture.go" || exit 1; \
	run_case() { \
		label=$$1; expected=$$2; offender=$$3; \
		output="$$(GOWORK=off "$(MAKE)" -s --no-print-directory verify-linux-crosscompile LINUX_CROSSCOMPILE_DIR="$$scratchdir" LINUX_CROSSCOMPILE_PKGS=. 2>&1)"; status=$$?; \
		printf '%s\n' "verify-linux-crosscompile-selftest: $$label (rc $$status)" "$$output"; \
		if { [ "$$expected" = pass ] && [ "$$status" -ne 0 ]; } || { [ "$$expected" = refuse ] && [ "$$status" -eq 0 ]; }; then \
			echo "ERROR: verify-linux-crosscompile-selftest: $$label expected $$expected, got rc $$status"; exit 1; \
		fi; \
		if [ -n "$$offender" ] && ! printf '%s\n' "$$output" | grep -Fq "$$offender"; then \
			echo "ERROR: verify-linux-crosscompile-selftest: $$label did not name $$offender"; exit 1; \
		fi; \
	}; \
	run_case clean pass ''; \
	printf '%s\n' '//go:build linux' '' 'package crossfixture' 'var _ = missingLinuxSymbol' > "$$scratchdir/broken_linux.go" || exit 1; \
	run_case linux-build-error refuse broken_linux.go; \
	rm "$$scratchdir/broken_linux.go" || exit 1; \
	printf '%s\n' '//go:build darwin' '' 'package crossfixture' 'var _ = missingDarwinSymbol' > "$$scratchdir/broken_darwin.go" || exit 1; \
	run_case darwin-excluded pass ''; \
	rm "$$scratchdir/broken_darwin.go" || exit 1; \
	printf '%s\n' '//go:build linux' '' 'package crossfixture' '//go:noescape' 'func compilerOnlyError() {}' > "$$scratchdir/broken_linux_test.go" || exit 1; \
	run_case linux-test-compile-error refuse broken_linux_test.go; \
	if ! printf '%s\n' "$$output" | grep -Fq 'go test -c . failed for GOOS=linux'; then \
		echo 'ERROR: verify-linux-crosscompile-selftest: test error did not reach test -c'; exit 1; \
	fi; \
	echo 'verify-linux-crosscompile-selftest: OK (clean and Darwin-only error pass; Linux build and test compilation errors refused)'

# Vet Windows production and test source across the workspace, and build and
# link it for each Windows release platform. The selftest drives this target.
.PHONY: verify-windows-test-vet verify-windows-test-vet-selftest
WINDOWS_TEST_VET_DIR ?= $(CURDIR)
verify-windows-test-vet:
	@internal/scripts/verify-windows-test-vet "$(WINDOWS_TEST_VET_DIR)" $(filter windows/%,$(RELEASE_PLATFORMS))

verify-windows-test-vet-selftest:
	@internal/scripts/verify-windows-test-vet-selftest "$(CURDIR)" "$(MAKE)"

# Ratchet ineffassign across platform-specific source in every go.work module.
.PHONY: verify-ineffassign verify-ineffassign-selftest
INEFFASSIGN_DIR ?= $(CURDIR)
INEFFASSIGN_GOOS ?= darwin linux windows
verify-ineffassign: | check-build-toolchain
	@$(RESOLVE_GOLANGCI_LINT); \
	internal/scripts/verify-ineffassign "$(INEFFASSIGN_DIR)" "$$bin" $(INEFFASSIGN_GOOS)

verify-ineffassign-selftest: | check-build-toolchain
	@internal/scripts/verify-ineffassign-selftest "$(CURDIR)" "$(MAKE)"

# lint-gofmt fails when any tracked, non-vendor, non-generated .go file is not
# gofmt-clean. Root cause it closes: gofmt was enforced by NEITHER make check
# NOR CI, so format drift accumulated silently. Wired into check-impl below so it
# rides the pre-push hook + the GitHub Actions CI drift-gate. See
# internal/scripts/lint-gofmt for scope/exclusions.
lint-gofmt:
	internal/scripts/lint-gofmt

# lint-gofmt-selftest proves the guard above actually fires on a known offender.
# A guard that always returns OK is no guard at all — the same lesson as every
# other selftest in this Makefile.
#
# Writes an intentionally-unformatted .go file at a UNIQUE per-process temp path
# OUTSIDE the repo tree, feeds it to the REAL gate via LINT_GOFMT_EXTRA_FILES
# (so the selftest exercises internal/scripts/lint-gofmt, not raw gofmt), and
# asserts the run exits non-zero AND names the offender. The temp path makes the
# selftest concurrency-safe: two concurrent runs never collide on a fixed
# scratch file, and the offender never lives in a scanned tree directory, so a
# concurrent run's real lint-gofmt cannot see it.
lint-gofmt-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_gofmt_selftest.XXXXXX")"; \
	offender="$$scratchdir/_gofmt_selftest_offender.go"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	printf '%s\n' 'package x' 'func  F( ){' 'x:=1' '_ = x' '}' > "$$offender"; \
	output="$$(LINT_GOFMT_EXTRA_FILES="$$offender" internal/scripts/lint-gofmt 2>&1)"; status=$$?; \
	if [ $$status -eq 0 ]; then \
		echo "ERROR: lint-gofmt-selftest: guard did NOT fire on intentional offender."; \
		echo "       internal/scripts/lint-gofmt is broken — it must reject a non-gofmt .go file."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	if ! printf '%s\n' "$$output" | grep -q "$$offender"; then \
		echo "ERROR: lint-gofmt-selftest: guard failed without naming the offender file."; \
		printf '%s\n' "$$output"; \
		exit 1; \
	fi; \
	echo "lint-gofmt-selftest: OK (guard correctly rejected a non-gofmt .go file)"

# check-build-toolchain is the FAIL-CLOSED, EARLY pre-flight for `make check`.
#
# It refuses in seconds when the Go that will BUILD the binaries under test is
# not the toolchain pinned by go.work (falling back to go.mod), instead of
# letting a full ~6 minute, ~800 line run end in a CAPSTONE instrument failure
# (test/e2e/testdata/ah/prepare.py: `instrument failure:
# binary_toolchain_mismatch: built=go1.27.1 pinned=go1.24.4 (go.work)`).
#
# WIRING, and why it is more than "listed first":
#   - `check:` runs it UNLOCKED, BEFORE taking the flock. A mismatched shell
#     must not queue behind another run's lock only to fail.
#   - `check-impl:` lists it first, so direct/unlocked invocations are covered.
#     CI runs with WEFT_CHECK_NO_LOCK set and may run make in parallel.
#   - Listing it first is NOT sufficient under `make -j`: prerequisites build in
#     parallel, so vet could start before the pre-flight finished. Every
#     check-impl prerequisite (or transitive prerequisite) whose recipe invokes
#     the Go toolchain therefore carries it as an ORDER-ONLY prerequisite
#     (`| check-build-toolchain`) via the shared GO_TOOLCHAIN_ORDER_ONLY list
#     below. GNU make 3.81 on this machine supports order-only prerequisites.
#     The list is derived by READING recipes, not guessed; a target that runs
#     only shell/grep is not listed. Transitive ones are attached where the Go
#     invocation actually happens (e.g. `generate` and `stage-bundled-binary`,
#     so `verify-generated` and `test` are ordered through them).
#
# PIN RESOLUTION IS SHARED (internal/scripts/go-toolchain-pin.sh), the same
# helper lint-gofmt sources; the script restates no version.
#
# See internal/scripts/check-build-toolchain for the boundary statement (it
# checks the BUILD toolchain, NOT the golangci-lint pin and NOT CI) and the
# exit-code rationale (2 = the run cannot be evaluated).
check-build-toolchain:
	internal/scripts/check-build-toolchain

.PHONY: check-supported-build-toolchain
check-supported-build-toolchain:
	internal/scripts/check-build-toolchain --support-only

# Guard plugin compilation as well as the host, including parallel Make.
# Keep these edges separate: provenance fixtures extract the recipe headers.
build stage-bundled-binary: | check-supported-build-toolchain

# Exercise copied real scripts and Make recipes with synthetic curl evidence.
# The tests include obsolete-pin/build controls and the effective-edge mutant.
check-build-toolchain-selftest:
	go test -count=1 -p 2 ./internal/scripts -run '^TestBuildToolchain'

# CHECK_IMPL_GATES is the deploy gate roster. Both check implementations use
# it, with the default exclusions applied at check-impl.
#
# Why one variable and not a second hand-maintained list: a copy of check-impl's
# prerequisites would silently stop covering a gate added later, so the pre-flight
# ordering would quietly rot. Deriving the ordered set from the gates themselves
# cannot.
# These gates have an unconditional omission in check-impl, independent of
# the path-based selector and its fallback.
CHECK_FULL_ONLY_GATES := verify-ineffassign verify-ineffassign-selftest
CHECK_IMPL_GATES := \
	check-workflow-visibility \
	check-workflow-visibility-selftest \
	lint-mirror-doc-links \
	lint-mirror-doc-links-selftest \
	test-ah-source-snapshot \
	verify-test-worker-keychain \
	vet \
	verify-doc-regions \
	verify-doc-regions-selftest \
	verify-module-selfcontained \
	verify-module-selfcontained-selftest \
	verify-linux-crosscompile \
	verify-linux-crosscompile-selftest \
	verify-windows-test-vet \
	verify-windows-test-vet-selftest \
	$(CHECK_FULL_ONLY_GATES) \
	verify-skill-descriptions \
	verify-generated \
	verify-generated-selftest \
	verify-bundled-package \
	verify-bundled-package-selftest \
	stage-bundled-package-selftest \
	check-lock-selftest \
	lint-core-purity \
	lint-pending-purity \
	lint-comment-id-leak \
	lint-comment-id-leak-selftest \
	lint-daemon-method-consts \
	lint-test-history \
	lint-test-history-selftest \
	lint-table-ownership \
	lint-sql-offset \
	lint-order-by-tiebreak \
	lint-timefmt \
	lint-core-vocab \
	lint-home-resolution \
	lint-home-resolution-selftest \
	lint-freshness-vocab \
	lint-docs-vocab \
	lint-docs-vocab-selftest \
	lint-oss-product-refs \
	lint-oss-product-refs-selftest \
	lint-skill-topics \
	lint-skill-topics-selftest \
	lint-wire-detail-leak \
	lint-wire-payload-shape \
	lint-wire-payload-shape-selftest \
	lint-wire-payload-shape-name-selftest \
	lint-wire-payload-shape-usage-selftest \
	lint-wire-payload-shape-violation-selftest \
	lint-wire-payload-shape-protocolerror-selftest \
	lint-gofmt \
	lint-gofmt-selftest \
	verify-golangci-lint-version-selftest \
	verify-hook-gofmt-selftest \
	verify-hook-m0-inventory-selftest \
	lint-file-length \
	lint-file-length-selftest \
	lint-docs-identifiers \
	lint-docs-identifiers-selftest \
	guard-old-history-selftest \
	publication-cut-selftest \
	lint-absolute-symlinks \
	lint-absolute-symlinks-selftest \
	check-package-budgets \
	check-package-budgets-selftest \
	test \
	test-integration \
	check-modules \
	check-wire-compat \
	check-shard-selftest \
	go-work-modules-selftest

.PHONY: check-workflow-visibility check-workflow-visibility-selftest
check-workflow-visibility:
	@internal/scripts/check-workflow-visibility

check-workflow-visibility-selftest: check-workflow-visibility
	@internal/scripts/check-workflow-visibility-selftest

# TRANSITIVE_GO_TOOLCHAIN_GATES is the RESIDUE that cannot be derived from
# CHECK_IMPL_GATES: prerequisites of those gates which are not themselves gates
# and whose recipes invoke the Go toolchain. Derived by reading the recipes, not
# guessed: `generate` and every generate-* it pulls in (verify-generated needs
# them; generate cannot order them, since a prerequisite is not ordered by its
# dependent's order-only prerequisite), `stage-bundled-package`
# (verify-bundled-package), and `stage-bundled-binary` (`test`, `parity-suite`,
# `test-integration`). Every generate-* is listed individually, including the
# ones reached only through `generate`, for the same reason.
TRANSITIVE_GO_TOOLCHAIN_GATES := \
	generate \
	generate-doc-regions \
	generate-gate-inventory \
	generate-skill-descriptions \
	generate-sdlc-scoring \
	generate-lifecycle \
	generate-m0-coverage-tables \
	generate-schemas \
	generate-served-docs \
	generate-weft-process \
	stage-bundled-package \
	stage-bundled-binary

# Order-only (`|`) because the pre-flight is not an input to these targets, only a
# precondition: a mismatched shell must fail in seconds rather than partway
# through the gate. `check-build-toolchain-selftest`, which drives the script with
# a fake `go` and must be runnable even while the pre-flight would refuse, is not
# a gate: make test runs its tests, and the target stays callable on its own.
#
# GOAL-SCOPED, and that is load-bearing. `$(X): | check-build-toolchain` is
# unconditional: it attaches the pre-flight to each named target for EVERY goal,
# so `make build`, `make test`, `make generate`, `make vet` and `make lint-gofmt`
# would all start refusing. Building from source with a newer-than-pin Go is
# legitimate (only the check run needs the pinned toolchain), so the rule
# applies only when check-impl is actually being made. `make check` reaches check-impl through `$(MAKE) check-impl`, and the
# goal is re-evaluated in that sub-make, so the guard is in force there too (see
# the sub-make tail of the `check:` recipe).
ifneq ($(filter check-impl check-full-impl check-shard-impl,$(MAKECMDGOALS)),)
$(CHECK_IMPL_GATES) $(TRANSITIVE_GO_TOOLCHAIN_GATES): | check-build-toolchain
# The daily Go build-cache trim runs here, once and to completion, so no timed
# gate is the first go command to exit after a stale trim.txt (see the script).
# Every toolchain gate orders after it; it
# orders after the pin check so it trims with the pinned go. Checked from the
# make database by internal/scripts/go_cache_trim_test.go.
go-cache-trim-preflight: | check-build-toolchain
$(CHECK_IMPL_GATES) $(TRANSITIVE_GO_TOOLCHAIN_GATES): | go-cache-trim-preflight
endif

.PHONY: go-cache-trim-preflight
go-cache-trim-preflight:
	internal/scripts/go-cache-trim-preflight

# The repository tool validates these private goals against the effective
# check-full-impl graph before running them. Plain check reads no split inputs.
.PHONY: check-shard-inventory check-shard-impl check-shard-root-test check-shard-selftest
check-shard-inventory:
	@$(if $(strip $(check_default_packages)$(check_skip_flag)),$(error full shard inventory cannot omit tests))
	@$(info gates=$(CHECK_IMPL_GATES))
	@$(info root=$(ROOT_TEST_PATTERN))
	@$(info serial=$(TIMING_SENSITIVE_PKGS))
	@$(info filter=$(TIMING_SENSITIVE_PKG_RE))
	@$(info integration_tag=$(INTEGRATION_TEST_TAG))
	@$(info integration=$(INTEGRATION_TEST_PATTERN))
	@$(info nested=$(NESTED_TEST_PATTERN))
	@$(info timeout=$(GO_TEST_TIMEOUT))
	@$(info serial_timeout=$(SERIAL_TEST_TIMEOUT))
	@$(info root_test_flags=$(ROOT_TEST_FLAGS))
	@$(info parallel_dispatch=$(value test_parallel_packages))
	@$(info parallel_template=$(call test_parallel_command,FLAGS,PACKAGES))
	@$(info serial_template=$(call test_serial_command,FLAGS,PACKAGES))
	@$(info test_legs=$(strip $(call test_run_legs,PARALLEL,SERIAL)))
	@:

check-shard-impl: check-build-toolchain $(CHECK_SHARD_GOALS)
check-shard-root-test: stage-bundled-binary
	@$(call test_run_legs,\
		$(if $(strip $(CHECK_SHARD_PARALLEL)),$(call test_parallel_command,$(ROOT_TEST_FLAGS),$(CHECK_SHARD_PARALLEL)),:),\
		$(if $(strip $(CHECK_SHARD_SERIAL)),$(call test_serial_command,,$(CHECK_SHARD_SERIAL)),:))

# Runs the split gate's own test suite.
check-shard-selftest:
	python3 -B -m unittest discover -s tools/check-shard -p 'test_*.py'

ifneq ($(filter check-shard-impl,$(MAKECMDGOALS)),)
check-shard-root-test: | check-build-toolchain go-cache-trim-preflight
endif

# lint-file-length is the v7.18 architectural meta.
# The .githooks/pre-commit scanner only fires on STAGED files in the current
# commit, so a file that grew past the cap in an earlier commit is invisible
# until the NEXT (often unrelated) agent's commit touches it — and that agent
# pays the blocked-commit cost. This whole-tree scan closes the blind spot at
# `make check` time, which the pre-push hook runs on every weft push.
#
lint-file-length:
	internal/scripts/lint-file-length

# lint-file-length-selftest proves the guard above actually fires on a known
# offender. A guard that always returns OK is no guard at all — same lesson as
# the v6.10.x silent-fallback bug and the pattern shared by every other
# selftest in this Makefile.
#
# Writes a temporary _file_length_selftest_offender.go file with 1001 lines of
# padding under a non-allowlisted package, invokes lint-file-length, asserts
# the run exits non-zero AND mentions the offender, then deletes the file.
# Build tag selftest_only_never_built keeps `go build` blind to the file
# (the scanner reads bytes via wc, not via go build, so the file is still
# scanned).
#
# IMPORTANT: the production scanner uses git ls-files. The selftest passes the
# temporary offender through LINT_FILE_LENGTH_EXTRA_FILES so it can stay
# untracked and avoid mutating the caller's git index.
lint-file-length-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_file_length_selftest.XXXXXX")"; \
	offender="$$scratchdir/_file_length_selftest_offender.go"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	{ \
		echo '// Self-test offender for lint-file-length. Intentionally NOT marked'; \
		echo '// with the "Code generated ... DO NOT EDIT" header (that header'; \
		echo '// would exempt the file from the cap, defeating the test).'; \
		echo '//go:build selftest_only_never_built'; \
		echo '// +build selftest_only_never_built'; \
		echo 'package scripts'; \
		i=0; while [ $$i -lt 1001 ]; do echo "// padding line $$i"; i=$$((i + 1)); done; \
	} > "$$offender"; \
	output=$$(LINT_FILE_LENGTH_EXTRA_FILES="$$offender" $$MAKE_FOR_SHELL --no-print-directory lint-file-length 2>&1); status=$$?; \
	if [ $$status -eq 0 ]; then \
		echo "ERROR: lint-file-length-selftest: guard did NOT fire on intentional offender."; \
		echo "       The lint target above is broken — it must reject a .go file over 1000 lines."; \
		echo "       File the offender was: $$offender"; \
		exit 1; \
	fi; \
	if ! printf '%s\n' "$$output" | grep -q "$$offender"; then \
		echo "ERROR: lint-file-length-selftest: guard failed without naming the offender file."; \
		printf '%s\n' "$$output"; \
		exit 1; \
	fi; \
	echo "lint-file-length-selftest stage 1: OK (guard correctly rejected 1001-line non-allowlisted .go file)"; \
	echo "lint-file-length-selftest stage 2: verifying shared config (internal/scripts/file-length-config.sh) publishes required symbols..."; \
	if ! bash -c '. internal/scripts/file-length-config.sh \
		&& [ -n "$$FILE_LENGTH_MAX_LINES" ] \
		&& [ -n "$$FILE_LENGTH_TEST_MAX_LINES" ] \
		&& [ -n "$$FILE_LENGTH_EXCLUDE_REGEX" ] \
		&& type file_length_excluded_by_name >/dev/null 2>&1 \
		&& type file_length_has_generated_marker >/dev/null 2>&1 \
		&& type file_length_cap_for >/dev/null 2>&1 \
		&& type file_length_count_lines >/dev/null 2>&1'; then \
		echo "ERROR: lint-file-length-selftest stage 2: shared config file does not publish all required symbols."; \
		echo "       Required: FILE_LENGTH_MAX_LINES, FILE_LENGTH_TEST_MAX_LINES, FILE_LENGTH_EXCLUDE_REGEX, file_length_excluded_by_name, file_length_has_generated_marker, file_length_cap_for, file_length_count_lines"; \
		echo "       This catches a malformed config file before either consumer (pre-commit hook OR whole-tree scanner) is invoked."; \
		exit 1; \
	fi; \
	echo "lint-file-length-selftest stage 2: OK (shared config publishes all 7 required symbols)"

# lint-docs-identifiers enforces that every committed text file (not only
# Markdown) carries no leaked local absolute paths, machine-local worktree or
# volume paths, local-checkout markers, or bare personal repo-owner references.
# See internal/scripts/lint-docs-identifiers.
lint-docs-identifiers:
	internal/scripts/lint-docs-identifiers

# lint-docs-identifiers-selftest proves the guard above fires on a non-Markdown
# offender. It drives the real script through its extra-file hook and asserts
# the refusal is named. See internal/scripts/lint-docs-identifiers-selftest.
lint-docs-identifiers-selftest:
	internal/scripts/lint-docs-identifiers-selftest

# guard-old-history-selftest proves the pre-push old-history guard
# (internal/scripts/guard-old-history, run by .githooks/pre-push) decides every
# row of its decision table on fixture repositories, for each of the repository's
# two pre-publication roots: a deletion, a shallow clone, a clone without an old
# root, a new-root commit, an empty remote, a remote main missing locally, a
# pre-cut remote, and old branches and tags into a post-cut remote, plus an
# unreadable object name, and a refusal arm per root proving old ancestry is
# refused and names the matching root. Each refusal prints its message.
guard-old-history-selftest:
	internal/scripts/guard-old-history-selftest

# publication-cut-selftest proves internal/scripts/publication-cut on fixture
# repositories in a temp dir. The publication cut is re-cut locally only, so the
# rehearsal is hermetic: gitleaks is replaced by a stub through
# WEFT_PUBLICATION_CUT_GITLEAKS, which is why this target can join the default
# gate. It asserts the happy path (one parentless R, tree(R) == tree(P), the
# fixed author/committer, the old-history guard refusing P's ancestry), every
# refusal (URL, scp-style, non-bare and non-empty targets, an unresolvable
# commit) leaving the target unchanged, the gitleaks finding/failure mapping to
# exit 1 and exit 2, and the private-name control refusal plus a hidden-term
# finding that never prints the term.
publication-cut-selftest:
	internal/scripts/publication-cut-selftest

.PHONY: lint-mirror-doc-links lint-mirror-doc-links-selftest
lint-mirror-doc-links:
	go run ./tools/lint-mirror-doc-links

lint-mirror-doc-links-selftest:
	+@sh internal/scripts/lint-mirror-doc-links-selftest "$(MAKE)"

# lint-absolute-symlinks fails when a tracked symlink points at a machine-local
# absolute path (POSIX absolute, `~/`, or a Windows absolute/UNC path). weft is
# open-source-bound; such a target is broken on every other checkout and leaks
# the maintainer's home layout into the public record. A relative symlink
# resolves everywhere and passes. It enumerates the git index, so a
# reintroduction is caught at commit time. See tools/lint-absolute-symlinks.
lint-absolute-symlinks:
	go run ./tools/lint-absolute-symlinks

# lint-absolute-symlinks-selftest proves the guard above actually fires: it
# builds the guard, stages an intentionally absolute symlink in a throwaway
# fixture repository and asserts exit exactly 1 naming the offender, then stages
# a relative symlink in a second fixture and asserts exit 0, then runs the
# package tests (classification table, exit-code contract, vacuous refusal).
lint-absolute-symlinks-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_absolute_symlinks_selftest.XXXXXX")"; \
	fixture="$$scratchdir/offender"; \
	cleanfixture="$$scratchdir/clean"; \
	cleanup() { rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	if ! go build -o "$$scratchdir/lint-absolute-symlinks" ./tools/lint-absolute-symlinks; then \
		echo "ERROR: lint-absolute-symlinks-selftest: failed to build guard binary."; \
		exit 1; \
	fi; \
	mkdir -p "$$fixture" "$$cleanfixture"; \
	git -C "$$fixture" init -q; \
	ln -s /nonexistent/absolute-target "$$fixture/abs-link-fixture.sh"; \
	git -C "$$fixture" add abs-link-fixture.sh; \
	output="$$("$$scratchdir/lint-absolute-symlinks" "$$fixture" 2>&1)"; status=$$?; \
	if [ "$$status" -ne 1 ]; then \
		echo "ERROR: lint-absolute-symlinks-selftest: guard exited $$status on intentional offender; want exactly 1."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$output" | grep -q "abs-link-fixture.sh"; then \
		echo "ERROR: lint-absolute-symlinks-selftest: guard failed without naming the offender file."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	git -C "$$cleanfixture" init -q; \
	printf 'target body\n' > "$$cleanfixture/target.sh"; \
	ln -s target.sh "$$cleanfixture/alias.sh"; \
	git -C "$$cleanfixture" add target.sh alias.sh; \
	if ! "$$scratchdir/lint-absolute-symlinks" "$$cleanfixture" > /dev/null 2>&1; then \
		echo "ERROR: lint-absolute-symlinks-selftest: guard refused a clean fixture with a relative symlink."; \
		exit 1; \
	fi; \
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-absolute-symlinks && \
	echo "lint-absolute-symlinks-selftest: OK (guard fired on absolute symlink, allowed relative symlink, package tests pass)"

# parity-suite runs the v8.8 cross-mode domain-extraction parity gate.
# A dedicated target permits a focused local rerun. check-impl does not invoke it:
# make test already runs these tests, so a failure fails that leg of the check job
# and shows in its output. Coverage map (one test per AC dimension):
#
#   TestCrossModeParity_OwnerSelection       — basic/local/cloud + non-SDLC
#   TestCrossModeParity_ToolCatalogRefresh   — no duplicate registration on flip
#   TestCrossModeParity_StorageProvider      — per-mode storage ownership
#   TestCrossModeParity_ResourceProvider     — per-mode resources ownership
#   TestCrossModeParity_ReviewProvider       — per-mode review ownership
#   TestCrossModeParity_DaemonProvider       — per-mode daemon ownership
#   TestCrossModeParity_ContextProvider      — non-SDLC knowledge surface
#   TestCrossModeParity_DomainDisabled       — SDLC removed, platform survives
#
# Plus the existing structural parity guards (re-run here so the suite is
# a single self-contained checkpoint):
#
#   TestComponentRouterParity_*              — router method parity
#   TestPluginPrecedence_*                   — manifest-driven owner table
#   TestToolsHandler_NoDuplicateRegistrations_AllModes
#   TestComposition_FixtureSync              — cloud manifest fixture canary
#   TestNoDirectRegisterCalls                — RegisterOwned-only invariant
#   TestInternalMCPHasNoSDLCDomainImplementations
#
# -count=1 forces a fresh execution (no cached pass results) per
# feedback_make_test_cache_masks_failures — a stale cache here would defeat
# the gate's purpose.
parity-suite: stage-bundled-binary
	@echo "=== v8.8 cross-mode domain-extraction parity suite ==="
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 -v -run '^TestCrossModeParity_|^TestComponentRouterParity_|^TestPluginPrecedence_|^TestToolsHandler_NoDuplicateRegistrations_|^TestComposition_FixtureSync$$|^TestNoDirectRegisterCalls$$|^TestInternalMCPHasNoSDLCDomainImplementations$$' \
		$(PARITY_APP_PKGS) \
		$(PARITY_MODEL_PKGS) \
		$(PARITY_INTEGRATION_PKGS)
	@echo "=== parity-suite passed ==="

# lint-comment-id-leak fails when a Go comment or scoped non-Go provenance file
# carries a 15+ digit run — almost always a leaked internal work-item ID that
# must not ship in the public OSS repo. Go files are comments-only (go/ast), so
# code and string literals are not matched. Non-Go scope is limited to Makefile
# and internal/scripts/** to avoid fixture false positives.
# Train markers ("vN.M"/"Wave"/"P<n>") remain out of scope.
lint-comment-id-leak:
	go run ./tools/lint-comment-id-leak

# lint-comment-id-leak-selftest proves the guard fires on synthetic Go-comment
# and scoped non-Go offenders, suppresses same-line allow-token cases, and
# ignores out-of-scope files. It also injects JSON and .md offenders at UNIQUE
# temp paths via LINT_COMMENT_ID_LEAK_EXTRA_FILES into a built guard binary and
# asserts exit EXACTLY 1 (2 is an operational failure that never scanned the
# offender) with each offender named, proving the whole-tree ID rule's real gate
# path reaches tracked .md documentation. Fixtures are SYNTHETIC ids built at run
# time, so the selftest does not itself leak anything.
lint-comment-id-leak-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_comment_id_leak_selftest.XXXXXX")"; \
	offender="$$scratchdir/_comment_id_leak_selftest_offender.json"; \
	md_offender="$$scratchdir/_comment_id_leak_selftest_offender.md"; \
	printf '{"task": "%s"}\n' "$$(printf '7%.0s' $$(seq 1 19))" > "$$offender"; \
	printf 'Historical note: see work item %s.\n' "$$(printf '9%.0s' $$(seq 1 19))" > "$$md_offender"; \
	if ! go build -o "$$scratchdir/lint-comment-id-leak" ./tools/lint-comment-id-leak; then \
		rm -rf "$$scratchdir"; \
		echo "ERROR: lint-comment-id-leak-selftest: failed to build guard binary."; \
		exit 1; \
	fi; \
	output="$$(LINT_COMMENT_ID_LEAK_EXTRA_FILES="$$offender" "$$scratchdir/lint-comment-id-leak" 2>&1)"; status=$$?; \
	md_output="$$(LINT_COMMENT_ID_LEAK_EXTRA_FILES="$$md_offender" "$$scratchdir/lint-comment-id-leak" 2>&1)"; md_status=$$?; \
	rm -rf "$$scratchdir"; \
	if [ "$$status" -ne 1 ]; then \
		echo "ERROR: lint-comment-id-leak-selftest: guard exited $$status on intentional JSON offender; want exactly 1."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$output" | grep -q "_comment_id_leak_selftest_offender.json"; then \
		echo "ERROR: lint-comment-id-leak-selftest: guard failed without naming the JSON offender file."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if [ "$$md_status" -ne 1 ]; then \
		echo "ERROR: lint-comment-id-leak-selftest: guard exited $$md_status on intentional .md offender; want exactly 1."; \
		echo "$$md_output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$md_output" | grep -q "_comment_id_leak_selftest_offender.md"; then \
		echo "ERROR: lint-comment-id-leak-selftest: guard failed without naming the .md offender file."; \
		echo "$$md_output"; \
		exit 1; \
	fi; \
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-comment-id-leak || exit 1; \
	echo "lint-comment-id-leak-selftest: OK (whole-tree rule fired on injected JSON and .md offenders)"

# lint-daemon-method-consts fails when a duplicate daemon wire-protocol
# constant block (method names / error codes) reappears outside the single
# declaration site internal/daemon/daemonproto (R3 D2 collapsed three
# hand-mirrored copies onto it; R3 D6 added this guard). The canonical
# vocabulary is re-derived from the daemonproto source at lint time, so the
# guard has no second copy of the list to drift.
lint-daemon-method-consts:
	go run ./tools/lint-daemon-method-consts

# lint-daemon-method-consts-selftest proves the guard fires on a synthetic
# two-const mirror block, ignores call-site literals / single consts /
# vendor / generated files, exempts the canonical package, and honors the
# per-line allow token.
lint-daemon-method-consts-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-daemon-method-consts

# lint-test-history fails when a test depends on the repository's own Git
# history: a git call naming a fixed commit, or a skip taken when that history
# is missing. A clone of the published repository has a single root, so such a
# test fails or silently stops covering anything. Old content a test needs
# belongs in testdata with its provenance. Missing bundled build artifacts
# must fail the test with the expected path and build command.
lint-test-history:
	go run ./tools/lint-test-history

# lint-test-history-selftest runs the built guard in a throwaway repository
# with a fixed-commit archive and a bundled build skip. It requires exit 1
# with both offending paths, then runs the package tests.
lint-test-history-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_test_history_selftest.XXXXXX")"; \
	if ! go build -o "$$scratchdir/lint-test-history" ./tools/lint-test-history; then \
		rm -rf "$$scratchdir"; \
		echo "ERROR: lint-test-history-selftest: failed to build guard binary."; \
		exit 1; \
	fi; \
	mkdir -p "$$scratchdir/repo/fixture" && \
	printf 'package fixture\nimport "os/exec"\nfunc old() { _ = exec.Command("git", "archive", "0934e0bbd") }\n' > "$$scratchdir/repo/fixture/history_offender_test.go" && \
	printf 'package fixture\nimport "testing"\nfunc probe(t *testing.T) { t.Skip("run make build") }\n' > "$$scratchdir/repo/fixture/bundled_offender_test.go" && \
	git -C "$$scratchdir/repo" init -q && git -C "$$scratchdir/repo" add fixture || { rm -rf "$$scratchdir"; echo "ERROR: lint-test-history-selftest: fixture setup failed."; exit 1; }; \
	output="$$(cd "$$scratchdir/repo" && "$$scratchdir/lint-test-history" 2>&1)"; status=$$?; \
	rm -rf "$$scratchdir"; \
	if [ "$$status" -ne 1 ]; then \
		echo "ERROR: lint-test-history-selftest: guard exited $$status on intentional offender; want exactly 1."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	for offender in fixture/history_offender_test.go fixture/bundled_offender_test.go; do \
		if ! printf '%s' "$$output" | grep -Fq "$$offender"; then \
			echo "ERROR: lint-test-history-selftest: guard failed without naming $$offender."; \
			echo "$$output"; \
			exit 1; \
		fi; \
	done; \
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-test-history || exit 1; \
	echo "lint-test-history-selftest: OK (guard refused both injected offenders)"

# lint-table-ownership fails when a store's schema source declares a CREATE
# TABLE for a table outside its bounded context (e.g. a quest table in the
# SDLC schema). It closes a gate class the core-purity lint misses: core-purity
# checks Go IMPORTS, not what SCHEMA a store materializes. The store ->
# allowed-tables ownership map lives in the tool; a static AST scan of
# CREATE TABLE literals per schema-source dir enforces it.
lint-table-ownership:
	go run ./tools/lint-table-ownership

# lint-table-ownership-selftest proves the guard rejects an injected offender
# (a quests table in the SDLC schema fixture), passes on a clean tree, skips
# transient rebuild temp tables / test / generated / dynamic-%s names, ignores
# CREATE TABLE in comments and cross-context FK REFERENCES, fails loud on a
# vacuous context, and keeps the per-context allowed sets disjoint.
lint-table-ownership-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-table-ownership

# lint-sql-offset permits paging-keyword SQL literals only in the shared SQLite
# emitter (core/sqlpaging.Append) and at sites carrying a per-site `lint-allow:` comment
# with a non-empty reason; an empty reason or a marker that suppresses nothing
# (stale) is refused with exit 2.
lint-sql-offset:
	go run ./tools/lint-sql-offset

# lint-sql-offset-selftest proves the AST guard's per-site authorization (empty
# reason refused), precision, stale-marker refusal, and non-vacuous behavior
# against fixtures and the real tree.
lint-sql-offset-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-sql-offset

# lint-order-by-tiebreak rejects timestamp-leading SQL ordering clauses without
# a second key, which otherwise leaves LIMIT/OFFSET membership nondeterministic.
lint-order-by-tiebreak:
	go run ./tools/lint-order-by-tiebreak

# lint-order-by-tiebreak-selftest proves the AST guard's clause parsing, waiver,
# real-tree, and non-vacuous behavior.
lint-order-by-tiebreak-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-order-by-tiebreak

# lint-timefmt rejects Format calls that emit a variable-width timestamp
# layout (time.RFC3339Nano / time.RFC3339 / non-canonical raw layout) so no
# new raw write can land in a lexically ordered SQLite column. Wire encodings
# that are parsed back carry an explicit timefmt-format-allow waiver.
lint-timefmt:
	go run ./tools/lint-timefmt

# lint-timefmt-selftest proves the guard fires on an injected raw-RFC3339Nano
# offender and stays clean on core/timefmt.Format and Parse (read path).
lint-timefmt-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-timefmt

# lint-core-vocab fails when a .go file under core/ names a specific cloud
# backend (cloud/C2/Cloud-Run vocabulary: C2, c2client, Cloud Run, GCS,
# Firestore, BigQuery, gcloud, GCP, Google Cloud). It closes a gate class the
# core-purity lint misses: core-purity checks Go IMPORTS, not the free TEXT of
# comments/strings/identifiers where the CB2 C2 comment-leaks lived. A raw-text
# scan of core/ with precise per-token word-boundary/case-sensitive regexes
# enforces the domain-neutral-runner invariant.
lint-core-vocab:
	go run ./tools/lint-core-vocab

# lint-core-vocab-selftest proves the guard rejects an injected offender (a C2
# token in a core/ fixture), passes on a clean tree, does NOT fire on the legit
# security term "command-and-control" / lowercase c2 / 0xC2 / MAX_C2 / near-miss
# tokens / storage.googleapis.com, keeps the escape token line-scoped, skips
# generated+vendor+testdata, scans core _test.go, fails loud on a vacuous tree,
# and confirms the REAL core/ tree is clean and non-vacuous.
lint-core-vocab-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-core-vocab

# lint-home-resolution rejects Go source that resolves the user's home through
# os/user (user.Current/user.Lookup/...) or a getpwuid call instead of $HOME.
# The isolation-checked gate runs under a fresh per-run HOME created by
# tools/check-runtime-isolation/run-isolated (KB eb256a90); that substitution is
# only equivalent while every lookup goes through $HOME. The scan is AST-based,
# so comments and string literals that mention os/user do not false-positive.
lint-home-resolution:
	go run ./tools/lint-home-resolution

# lint-home-resolution-selftest proves the guard fires: it injects an os/user
# offender at a UNIQUE temp path via LINT_HOME_RESOLUTION_EXTRA_FILES, runs a
# built guard binary, asserts exit EXACTLY 1 (2 is an operational/vacuous failure
# that never scanned the offender) and that the offender is named, then runs the
# package tests (import/selector/getpwuid offenders fire, prose survives, a
# marker line is still refused, the walk fails closed, the committed tree clean).
lint-home-resolution-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_home_resolution_selftest.XXXXXX")"; \
	offender="$$scratchdir/offender.go"; \
	printf 'package offender\n\nimport "os/user"\n\nvar _ = user.Current\n' > "$$offender"; \
	if ! go build -o "$$scratchdir/lint-home-resolution" ./tools/lint-home-resolution; then \
		rm -rf "$$scratchdir"; \
		echo "ERROR: lint-home-resolution-selftest: failed to build guard binary."; \
		exit 1; \
	fi; \
	output="$$(LINT_HOME_RESOLUTION_EXTRA_FILES="$$offender" "$$scratchdir/lint-home-resolution" 2>&1)"; status=$$?; \
	rm -rf "$$scratchdir"; \
	if [ "$$status" -eq 2 ]; then \
		echo "ERROR: lint-home-resolution-selftest: guard hit an operational/vacuous failure and never scanned the offender."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if [ "$$status" -ne 1 ]; then \
		echo "ERROR: lint-home-resolution-selftest: guard exited $$status on intentional offender; want exactly 1."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$output" | grep -q "offender.go"; then \
		echo "ERROR: lint-home-resolution-selftest: guard failed without naming the offender file."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-home-resolution; then \
		echo "ERROR: lint-home-resolution-selftest: package tests failed."; \
		exit 1; \
	fi; \
	echo "lint-home-resolution-selftest: OK (guard fired on injected os/user offender, committed tree clean)"

# lint-freshness-vocab fails when a Go file emits a host binary-freshness
# state/reason/mode/scope as a bare string literal instead of referencing the
# internal/freshness vocabulary. The wire values are a contract operators and
# scripts read from the daemon_freshness envelope, so a second literal at an
# emission site is the drift the vocabulary package exists to remove. It scans
# the WHOLE tree (not a hardcoded file list) and fails closed (exit 2) when the
# walk is degenerate — zero files, zero vocabulary importers, an empty
# enumerator, or the canonical emitter missing from scope.
lint-freshness-vocab:
	go run ./tools/lint-freshness-vocab

# lint-freshness-vocab-selftest proves the guard fires one offender per rule-2
# shape (assignment, composite-literal key, ==/!= comparison, switch case label,
# typed emitter argument), fires rule 1 on a bare reason literal in a file that
# IMPORTS the vocabulary (the bypass), does not fire on vocabulary references or
# on same-named fields in non-importers, honors the line-scoped escape token,
# skips generated/vendor/testdata/hidden/_test files and the vocabulary package,
# fails closed (exit 2) on every degenerate walk and on an empty enumerator, and
# confirms the REAL tree is clean and non-vacuous.
lint-freshness-vocab-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-freshness-vocab

# lint-docs-vocab enforces the SAME cloud-backend vocabulary as lint-core-vocab
# (single-sourced in tools/lintvocab) on committed Markdown under docs/ + specs/:
# public docs may say a cloud provider EXISTS and may document host-owned
# extension-point protocols, but must not document the closed-source provider's
# Google Cloud PRODUCT internals (Firestore/Pub-Sub/BigQuery/GCS/Cloud Run) or
# its "C2" control-plane name as first-class weft concepts. Dated historical
# artifacts (release notes, design-history specs, audits) are excluded via the
# acceptedPaths list in tools/lint-docs-vocab/main.go with a recorded reason.
lint-docs-vocab:
	go run ./tools/lint-docs-vocab

# lint-docs-vocab-selftest proves the guard fires: it injects an intentionally-
# leaky doc (naming Firestore + Pub/Sub) at a UNIQUE temp path via
# LINT_DOCS_VOCAB_EXTRA_FILES, runs a built guard binary so the real program
# status is preserved, and asserts the run exits EXACTLY 1 and names the
# offender. Exit 2 is rejected explicitly as an operational/file-open failure
# that never scanned the offender. It then confirms the committed docs/specs
# tree passes and runs the package unit tests (each shared token fires;
# lowercase code symbols survive; the accepted-path set is pinned).
lint-docs-vocab-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_docs_vocab_selftest.XXXXXX")"; \
	offender="$$scratchdir/_docs_vocab_selftest_offender.md"; \
	printf '# Offender\n\nThis doc documents the Firestore schema and a Pub/Sub topic.\n' > "$$offender"; \
	if ! go build -o "$$scratchdir/lint-docs-vocab" ./tools/lint-docs-vocab; then \
		rm -rf "$$scratchdir"; \
		echo "ERROR: lint-docs-vocab-selftest: failed to build guard binary."; \
		exit 1; \
	fi; \
	output="$$(LINT_DOCS_VOCAB_EXTRA_FILES="$$offender" "$$scratchdir/lint-docs-vocab" 2>&1)"; status=$$?; \
	rm -rf "$$scratchdir"; \
	if [ "$$status" -eq 2 ]; then \
		echo "ERROR: lint-docs-vocab-selftest: guard hit an operational/file-open error and never scanned the offender."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if [ "$$status" -ne 1 ]; then \
		echo "ERROR: lint-docs-vocab-selftest: guard exited $$status on intentional offender; want exactly 1."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$output" | grep -q "_docs_vocab_selftest_offender.md"; then \
		echo "ERROR: lint-docs-vocab-selftest: guard failed without naming the offender file."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-docs-vocab || exit 1; \
	echo "lint-docs-vocab-selftest: OK (guard fired on injected Firestore/Pub-Sub offender, committed tree clean)"

# lint-oss-product-refs checks tracked text for product names, Markdown for
# product descriptions, and shipping Go strings for legacy placement wording.
# Policy and exemptions: tools/lint-oss-product-refs/main.go.
lint-oss-product-refs:
	go run ./tools/lint-oss-product-refs

# lint-oss-product-refs-selftest proves the guard fires: it injects an offender
# at a UNIQUE temp path via LINT_OSS_PRODUCT_REFS_EXTRA_FILES, runs a built guard
# binary, asserts exit EXACTLY 1 (2 is an operational failure that never scanned
# the offender) and that the offender is named, then runs the package tests
# (each term fires, neutral wording and identifiers survive, exemptions pinned,
# committed tree clean).
lint-oss-product-refs-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_oss_product_refs_selftest.XXXXXX")"; \
	offender="$$scratchdir/_oss_product_refs_selftest_offender.md"; \
	printf '# Offender\n\nWhen the cloud plugin is active, pass root.\n' > "$$offender"; \
	gooffender="$$scratchdir/_oss_product_refs_selftest_offender.go"; \
	printf 'package x\n\n// %s vendors this package.\n' "weft-sdlc""-cloud" > "$$gooffender"; \
	stringoffender="$$scratchdir/_oss_product_refs_selftest_strings.go"; \
	printf 'package x\n\nconst legacyHelp = "target=cloud"\nconst legacyRefusal = "requires cloud mode"\n' > "$$stringoffender"; \
	if ! go build -o "$$scratchdir/lint-oss-product-refs" ./tools/lint-oss-product-refs; then \
		rm -rf "$$scratchdir"; \
		echo "ERROR: lint-oss-product-refs-selftest: failed to build guard binary."; \
		exit 1; \
	fi; \
	output="$$(LINT_OSS_PRODUCT_REFS_EXTRA_FILES="$$offender $$gooffender $$stringoffender" "$$scratchdir/lint-oss-product-refs" 2>&1)"; status=$$?; \
	rm -rf "$$scratchdir"; \
	if [ "$$status" -ne 1 ]; then \
		echo "ERROR: lint-oss-product-refs-selftest: guard exited $$status on intentional offender; want exactly 1."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$output" | grep -q "_oss_product_refs_selftest_offender.md" || \
	   ! printf '%s' "$$output" | grep -q "_oss_product_refs_selftest_offender.go"; then \
		echo "ERROR: lint-oss-product-refs-selftest: guard failed without naming both offender files (.md and .go)."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$output" | grep -q '_oss_product_refs_selftest_strings.go:3  names "target=cloud"' || \
	   ! printf '%s' "$$output" | grep -q '_oss_product_refs_selftest_strings.go:4  names "cloud mode"'; then \
		echo "ERROR: lint-oss-product-refs-selftest: guard missed legacy dispatch wording in Go strings."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-oss-product-refs || exit 1; \
	echo "lint-oss-product-refs-selftest: OK (guard fired on injected offender, committed tree clean)"

# lint-skill-topics fails when a bundled skill's `weft docs topic=X` reference
# names a topic absent from the docs registry (core + plugin-registered). It
# imports the bundled weft-local plugin and reads docs.Topics() as the
# authoritative registered set, so skill->topic drift cannot ship silently.
lint-skill-topics:
	go run ./tools/lint-skill-topics

# lint-skill-topics-selftest proves the guard fires: it injects a skill that
# references an unregistered topic at a UNIQUE temp path via
# LINT_SKILL_TOPICS_EXTRA_FILES and asserts the run exits non-zero and names the
# offender, then confirms the committed skills tree passes. It also runs the
# package unit tests.
lint-skill-topics-selftest:
	@scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_skill_topics_selftest.XXXXXX")"; \
	offender="$$scratchdir/_skill_topics_selftest_offender.md"; \
	printf '%s\n' '# Offender' '' 'Run `weft docs topic="definitely-not-a-registered-topic"` first.' > "$$offender"; \
	output="$$(LINT_SKILL_TOPICS_EXTRA_FILES="$$offender" go run ./tools/lint-skill-topics 2>&1)"; status=$$?; \
	rm -rf "$$scratchdir"; \
	if [ "$$status" -eq 0 ]; then \
		echo "ERROR: lint-skill-topics-selftest: guard did NOT fire on intentional offender."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	if ! printf '%s' "$$output" | grep -q "_skill_topics_selftest_offender.md"; then \
		echo "ERROR: lint-skill-topics-selftest: guard failed without naming the offender file."; \
		echo "$$output"; \
		exit 1; \
	fi; \
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-skill-topics || exit 1; \
	echo "lint-skill-topics-selftest: OK (guard fired on injected unregistered-topic offender, committed tree clean)"

# lint-wire-detail-leak rejects HTTP_* wire artifacts outside the HTTP
# transport packages and the stdio executor reading Model as a binary path,
# keeping transport/infra detail from bleeding into domain/config layers.
lint-wire-detail-leak:
	go run ./tools/lint-wire-detail-leak

# lint-wire-detail-leak-selftest proves the guard fires on an HTTP_* literal
# outside the transport package and on a stdio Model-as-binary read, while
# allowing the in-transport fallback, the escape token, and Model reads in
# non-stdio packages.
lint-wire-detail-leak-selftest:
	go test -timeout=$(GO_TEST_TIMEOUT) -count=1 ./tools/lint-wire-detail-leak

# check serializes the ENTIRE verification run across concurrent `make check`
# processes on the same machine via an advisory file lock, then delegates to
# check-impl. Two concurrent `make check` invocations therefore QUEUE serially
# (the second blocks on the lock until the first releases) rather than running
# simultaneously and starving each other.
#
# Why the WHOLE run and not just the heavy test phase: contention manifests in
# two distinct places. (1) Subprocess-deadline tests in internal/executor/* and
# the timing-sensitive internal/app suite starve when two runs share the CPU
# (addressed structurally too by internal/executor/executortest.Timeout(), which
# load-scales positive-path subprocess deadlines for targeted/unlocked runs).
# (2) The lint-*-selftest targets write fixed-path scratch offender files (e.g.
# internal/cli/_wireshape_selftest_offender.go) and then run the REAL whole-tree
# lint and expect it to fire; a concurrent run's REAL lint, executed in the fast
# prerequisite phase BEFORE any heavy-phase lock, would see the other run's
# scratch file and fail. A heavy-phase-only lock cannot guard that collision, so
# the lock must wrap the full run. The fast lint phase is cheap relative to the
# heavy suite, so serializing it adds negligible wall-clock cost.
#
# Set WEFT_CHECK_NO_LOCK=1 to bypass the lock. macOS does not ship util-linux
# flock by default; a missing flock falls back to the historical unlocked
# behavior (single-machine concurrent macOS runs remain exposed to the lint
# scratch-file collision until that is fixed at the source — tracked as a
# follow-up; install `flock` via Homebrew to serialize locally meanwhile).
#
# The locked command runs THROUGH internal/scripts/check-lock, which takes the
# lock with `flock -o` (close the descriptor before running the command) so no
# descendant inherits it — otherwise a single orphaned daemon left by a timed-out
# e2e capstone holds the machine-wide lock long after `make check` exits, wedging
# every later run. check-lock also names the current holder's pid(s) while it
# waits, so a lock that is already wedged is diagnosable from the message.
.PHONY: check-full check-full-impl
check check-full:
	@internal/scripts/check-build-toolchain
	@if command -v flock >/dev/null 2>&1 && [ -z "$${WEFT_CHECK_NO_LOCK:-}" ]; then \
		lockfile="$${TMPDIR:-/tmp}/weft-check-$$(id -u).lock"; \
		internal/scripts/check-lock "$$lockfile" sh tools/check-cpu-budget/run python3 -B tools/check-runtime-isolation/check.py --worker-keychain -- '$(MAKE)' $(if $(filter check-full,$@),check-full-impl,check-impl); \
	else \
		if [ -n "$${WEFT_CHECK_NO_LOCK:-}" ]; then \
			echo "==> WEFT_CHECK_NO_LOCK set; running make check without flock"; \
		else \
			echo "==> flock not found; running make check without lock"; \
		fi; \
		sh tools/check-cpu-budget/run python3 -B tools/check-runtime-isolation/check.py --worker-keychain -- $(MAKE) $(if $(filter check-full,$@),check-full-impl,check-impl); \
	fi

.PHONY: verify-test-worker-keychain
verify-test-worker-keychain: stage-bundled-binary
	@python3 -B tools/check-runtime-isolation/check.py --worker-keychain -- go test -count=1 -v -tags weft_worker_keychain_proof ./internal/cli -run '^TestCompleteRootScopedWorkerCredentialDerivation_DerivesOverDaemonPluginStdioAndPersists$$'

# check-lock-selftest proves the two properties check-lock exists for. Both arms
# use a lockfile INSIDE a scratch dir — never the real $TMPDIR/weft-check-<uid>.lock
# — and kill only the pids they recorded themselves.
#
# Arm 1 (AC2): a stand-in for check-impl starts a DETACHED long-lived child and
# exits. Immediately after check-lock returns, `flock -n` on the same lock must
# succeed while the child is still alive, i.e. the child inherited NO lock fd.
# macOS has no setsid, so the child detaches with `nohup sh -c ... &`, which is
# verified to outlive the flock command. Dropping `-o` from check-lock makes this
# arm fail (the child inherits the fd and wedges the lock) — that pair is the
# mutation proof.
#
# Arm 2 (AC4): hold the scratch lock from a background flock, wait on check-lock,
# and assert its message names that holder's pid.
check-lock-selftest:
	@if ! command -v flock >/dev/null 2>&1; then \
		echo "check-lock-selftest: SKIPPED (flock not found on PATH: make check runs unlocked here, so there is no lock fd to inherit; this is not a pass of the lock property)"; \
		exit 0; \
	fi; \
	scratchdir="$$(mktemp -d "$${TMPDIR:-/tmp}/weft_check_lock_selftest.XXXXXX")"; \
	scratchdir="$$(cd "$$scratchdir" && pwd -P)"; \
	cleanup() { [ -n "$${child:-}" ] && kill "$$child" 2>/dev/null; [ -n "$${holder:-}" ] && { pkill -P "$$holder" 2>/dev/null; kill "$$holder" 2>/dev/null; }; [ -n "$${waiter:-}" ] && kill "$$waiter" 2>/dev/null; rm -rf "$$scratchdir"; }; \
	trap cleanup EXIT INT TERM; \
	lock="$$scratchdir/check.lock"; \
	pidfile="$$scratchdir/child.pid"; \
	printf '%s\n' '#!/bin/sh' 'echo $$$$ > "$$1"' 'exec sleep 60' > "$$scratchdir/child.sh"; \
	printf '%s\n' '#!/bin/sh' 'nohup sh "$$1" "$$2" >/dev/null 2>&1 &' > "$$scratchdir/standin.sh"; \
	wait_pidfile() { for _ in $$(seq 1 50); do [ -s "$$1" ] && return 0; sleep 0.1; done; return 1; }; \
	out="$$(internal/scripts/check-lock "$$lock" sh "$$scratchdir/standin.sh" "$$scratchdir/child.sh" "$$pidfile" 2>&1)"; rc=$$?; \
	if [ "$$rc" -ne 0 ]; then echo "ERROR: check-lock-selftest: arm 1: check-lock exit = $$rc, want 0."; printf '%s\n' "$$out"; exit 1; fi; \
	if ! wait_pidfile "$$pidfile"; then echo "ERROR: check-lock-selftest: arm 1: the stand-in never recorded a child pid; the mutation did not apply."; exit 1; fi; \
	child="$$(cat "$$pidfile")"; \
	if ! kill -0 "$$child" 2>/dev/null; then echo "ERROR: check-lock-selftest: arm 1: the detached child ($$child) did not outlive the command; the arm cannot prove fd non-inheritance."; exit 1; fi; \
	flock -n -o "$$lock" -c ':'; probe=$$?; \
	if [ "$$probe" -ne 0 ]; then echo "ERROR: check-lock-selftest: arm 1: the lock was still held after check-lock returned (probe exit $$probe) — a descendant inherited the lock fd. Is the -o flag missing from check-lock?"; echo "holders: $$(lsof -t "$$lock" 2>/dev/null | tr '\n' ' ')"; exit 1; fi; \
	kill "$$child" 2>/dev/null; child=""; \
	flock -o "$$lock" -c 'sleep 30' & holder=$$!; \
	for _ in $$(seq 1 100); do flock -n -o "$$lock" -c ':' || break; sleep 0.1; done; \
	internal/scripts/check-lock "$$lock" true > "$$scratchdir/ac4.out" 2>&1 & waiter=$$!; \
	if command -v lsof >/dev/null 2>&1; then want="is held by pid(s): $$holder"; else want="holder could not be determined"; fi; \
	found=0; for _ in $$(seq 1 100); do grep -Fq "$$want" "$$scratchdir/ac4.out" && { found=1; break; }; sleep 0.1; done; \
	if [ "$$found" -ne 1 ]; then echo "ERROR: check-lock-selftest: arm 2: the waiting message did not contain '$$want' within 10s."; cat "$$scratchdir/ac4.out"; exit 1; fi; \
	kill "$$waiter" 2>/dev/null; waiter=""; pkill -P "$$holder" 2>/dev/null; kill "$$holder" 2>/dev/null; holder=""; \
	echo "check-lock-selftest: OK (arm 1: a detached child outlived check-lock and the lock was immediately free — no fd inherited; arm 2: a busy lock named the holder pid while waiting)"

# These drift guards were pre-push-only until now, so fresh clones and CI without
# `make hooks` merged drift green; PRs #1010/#1011 shipped a stale bundled schema
# that way. Keep the ~2s/~3s guards first so drift fails before the full suite.
test-effect-credential-hybrid:
	go -C core test -count=1 -v -run '^TestEffectCredentialHybrid(Protocol|HTTPS)Matrix$$' ./executor

# check-full-impl is the deploy gate: every gate, package and test. check-impl
# is the default: it omits the deploy-only gates and the registered suites in
# tools/check-selection/suites.json unless their own paths changed against the
# merge-base. A failed selector retains only the unconditional gate omissions.
# Run it once in the wrapped default submake, or on request for the read-only
# inventory.
check_comma := ,
check_shell_arg = '$(subst ','"'"',$(1))'
ifneq ($(filter check-impl check-selection-inventory,$(MAKECMDGOALS)),)
check_selection := $(shell selection=$$(python3 -B tools/check-selection/select_suites.py $(if $(filter check-selection-inventory,$(MAKECMDGOALS)),--explain)) && printf '%s\n' "$$selection" || printf '%s\n' 'check selection: selector failed; running all path-selected suites' >&2)
check_omitted_gates := $(CHECK_FULL_ONLY_GATES) $(subst $(check_comma), ,$(patsubst gates=%,%,$(filter gates=%,$(check_selection))))
check_omitted_packages := $(subst $(check_comma), ,$(patsubst packages=%,%,$(filter packages=%,$(check_selection))))
check_omitted_tests := $(patsubst skip=%,%,$(filter skip=%,$(check_selection)))
endif
check_default_packages = $(if $(filter check-impl,$(MAKECMDGOALS)),$(check_omitted_packages))
check_skip_flag = $(if $(and $(filter check-impl,$(MAKECMDGOALS)),$(check_omitted_tests)), -skip $(call check_shell_arg,$(check_omitted_tests)))
# The serial runner refuses to exclude a package it would not run, so pass only
# the omitted packages that belong to the serialized leg.
check_serial_exclusions = $(if $(check_default_packages),serial_excludes=""; for pkg in $(check_default_packages); do if printf '%s\n' "$$pkg" | grep -qE '$(TIMING_SENSITIVE_PKG_RE)'; then serial_excludes="$$serial_excludes -exclude-package $$pkg"; fi; done; )

# When a guard's fixture package is omitted, still run its live repository checks.
# Full and standalone test runs discover these checks in the ordinary package run.
ifneq ($(filter wefthq.dev/weft/tools/verify-module-selfcontained,$(check_default_packages)),)
test: check-run-binding-guard
endif
ifneq ($(filter wefthq.dev/weft/internal/scripts,$(check_default_packages)),)
test: check-makefile-test-guards
endif

.PHONY: check-run-binding-guard check-makefile-test-guards
check-run-binding-guard: | stage-bundled-binary
	$(call test_parallel_command,$(ROOT_TEST_FLAGS) -run '^TestNoStructEqualityOnRunBindings$$',./tools/verify-module-selfcontained)

check-makefile-test-guards: | stage-bundled-binary
	$(call test_parallel_command,$(ROOT_TEST_FLAGS) -run '^(TestGateTestInvocationsAreUncached|TestGoCacheTrimPreflightOrdersEveryToolchainGate|TestMakeTestRunsBothLegs)$$',./internal/scripts)

check-impl: check-build-toolchain $(filter-out $(check_omitted_gates),$(CHECK_IMPL_GATES))
check-full-impl: check-build-toolchain $(CHECK_IMPL_GATES)

.PHONY: check-selection-inventory
check-selection-inventory:
	@printf '%s\n' 'check:' $(call check_shell_arg,  omitted gates: $(check_omitted_gates)) $(call check_shell_arg,  package exclusion: $(check_omitted_packages)) $(call check_shell_arg,  test skip: $(check_omitted_tests))
	@printf '%s\n' 'check-full:' '  omitted gates:' '  package exclusion:' '  test skip:'

# The reader must stay outside go.work. Only hosted CI seeds a cold cache.
.PHONY: check-wire-compat
check-wire-compat:
ifeq ($(WEFT_CHECK_PUBLISHED_MODULES),1)
	GOWORK=off go -C tools/wirecompat mod download
endif
	@echo "Offline wire check (seed a cold cache with GOWORK=off go -C tools/wirecompat mod download)"
	@# Select the cached toolchain before disabling checksum database lookups.
	@export GOWORK=off GOPROXY=off GONOPROXY=none GOVCS='*:off'; \
		root=$$(go -C tools/wirecompat env GOROOT) || exit 1; \
		PATH="$$root/bin:$$PATH" GOSUMDB=off go -C tools/wirecompat test -mod=readonly -count=1 -v .

# check-modules runs `go test ./...` in every NESTED module (the root module is
# covered by `test`). Root `go test ./...` does not recurse into submodules (Go
# tooling limitation), so without this target sdlc-contract and core would
# silently never run their tests in CI.
#
# The module list is derived from go.work at RUNTIME by the shared
# internal/scripts/go-work-modules (--skip-root), which also owns the
# fail-closed refusal when the enumeration yields zero modules — the same
# mechanism `lint` uses. check-modules runs `go test -count=1 ./...` (never a
# cached result: a cached pass once hid a real core/routing failure from the
# gate after a schema change outside core) in every NESTED
# module: the `use .` root is skipped because `test` already runs it, while
# `lint` deliberately INCLUDES root there (it is the only whole-tree
# golangci-lint run; see that target).
check-modules:
	@set -eu; \
	work="$$(go env GOWORK)"; \
	workdir="$$(cd "$$(dirname "$$work")" && pwd -P)"; \
	mods="$$(internal/scripts/go-work-modules --skip-root)"; \
	for disk in $$mods; do \
		echo "==> go test $(NESTED_TEST_PATTERN) in $$disk"; \
		case "$$disk" in /*) dir="$$disk" ;; *) dir="$$workdir/$$disk" ;; esac; \
		( cd "$$dir" && go test -timeout=$(GO_TEST_TIMEOUT) -count=1 $(NESTED_TEST_PATTERN) ) || exit 1; \
	done

clean:
	rm -f weft weft-local $(BUNDLED_PLUGIN_BINARY) coverage.out coverage.html

test-e2e: build
	$(call test_serial_command,-v,./test/e2e/...)

canary: stage-bundled-binary
	go test -v -count=1 -p 1 -parallel 1 -timeout=$(CANARY_GO_TEST_TIMEOUT) -run '^TestDogfoodCanary_' ./test/e2e/...

# Cross-compile every binary the GitHub release workflow ships, into ./dist.
# Mirrors .github/workflows/release.yml so contributors can validate locally
# before tagging. Uses CGO_ENABLED=0 because weft uses pure-Go sqlite.
# Output format matches the published checksums.txt so contributors can
# verify against the same `sha256sum -c checksums.txt` command we document.
RELEASE_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

# Use sha256sum if present (Linux), otherwise shasum -a 256 (macOS default).
# Both emit the same on-disk format.
SHA256SUM := $(shell command -v sha256sum >/dev/null 2>&1 && echo "sha256sum" || echo "shasum -a 256")

# stage-and-build-host is the SINGLE source of truth for producing a release
# host binary that actually embeds the SDLC plugin. For one GOOS/GOARCH it:
#   1. cross-compiles weft-local into the embed path $(BUNDLED_PLUGIN_BINARY)
#      (the gitignored runtime slot that `//go:embed staged` picks up), then
#   2. cross-compiles the host ./cmd/weft, which embeds the plugin staged in (1).
# Both binaries are built for the SAME target platform — the host must embed a
# weft-local of its own arch (embed is a byte copy). CGO_ENABLED=0 throughout
# because weft uses pure-Go modernc.org/sqlite, so no C cross-toolchain is
# needed for any target.
#
# Inputs:
#   GOOS, GOARCH  — target platform (required)
#   HOST_OUT      — output path for the host binary (required)
#   PLUGIN_OUT    — optional: if set, also copy the staged plugin here (used by
#                   release-snapshot to publish the standalone weft-local-*)
#   VERSION       — stamped into both binaries (host: internal/cli.Version,
#                   plugin: main.Version)
#
# Both `make release-snapshot` (local validation) and the release CI
# pipeline call THIS target, so the
# "stage plugin then build host" sequence has exactly one definition and the
# two paths cannot drift. The release pipeline previously inlined only the host
# `go build` and never staged the plugin, shipping placeholder-only binaries
# that boot with no SDLC provider — extracting this shared target is the fix.
.PHONY: stage-and-build-host
stage-and-build-host:
	@test -n "$(GOOS)" || { echo "stage-and-build-host: GOOS is required"; exit 1; }
	@test -n "$(GOARCH)" || { echo "stage-and-build-host: GOARCH is required"; exit 1; }
	@test -n "$(HOST_OUT)" || { echo "stage-and-build-host: HOST_OUT is required"; exit 1; }
	@mkdir -p $(dir $(BUNDLED_PLUGIN_BINARY))
	@echo "Staging weft-local for $(GOOS)/$(GOARCH)..."
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build \
		-trimpath \
		-ldflags "-s -w -X main.Version=$(VERSION)" \
		-o "$(BUNDLED_PLUGIN_BINARY)" ./cmd/weft-local
	@if [ -n "$(PLUGIN_OUT)" ]; then cp "$(BUNDLED_PLUGIN_BINARY)" "$(PLUGIN_OUT)"; fi
	@echo "Building host $(HOST_OUT) for $(GOOS)/$(GOARCH) (embeds staged weft-local)..."
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build \
		-trimpath \
		-ldflags "-s -w -X wefthq.dev/weft/internal/cli.Version=$(VERSION) -X wefthq.dev/weft/internal/mcp.distributionBuild=release" \
		-o "$(HOST_OUT)" ./cmd/weft

release-snapshot:
	@rm -rf dist
	@mkdir -p dist
	@for platform in $(RELEASE_PLATFORMS); do \
		goos=$${platform%/*}; \
		goarch=$${platform#*/}; \
		suffix=""; \
		if [ "$${goos}" = "windows" ]; then suffix=".exe"; fi; \
		pout="weft-local-$(VERSION)-$${goos}-$${goarch}$${suffix}"; \
		out="weft-$(VERSION)-$${goos}-$${goarch}$${suffix}"; \
		$(MAKE) --no-print-directory stage-and-build-host \
			GOOS=$${goos} GOARCH=$${goarch} \
			HOST_OUT="dist/$${out}" \
			PLUGIN_OUT="dist/$${pout}" \
			VERSION=$(VERSION) || exit 1; \
	done
	@internal/scripts/release-checksums dist
	@echo
	@echo "Built $$(ls dist | grep -c ^weft) binaries:"
	@ls -lh dist
	@echo
	@echo "Verify with: (cd dist && $(SHA256SUM) -c checksums.txt)"
