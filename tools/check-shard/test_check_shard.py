"""Disposable fixture checks for the split gate."""
import copy
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import check_shard
import inventory

# The suite runs with the environment a split run may inherit, not the caller's:
# a gate host exporting an override such as WEFT_CHECK_NO_CPU_LIMIT=1 would
# otherwise make check_shard.environment refuse on that name before the override
# a test sets. WEFT_SHARD_ORACLE_BASE is the oracle test's opt-in input.
_HERMETIC_ENVIRON = patch.dict(os.environ, {
    name: value for name, value in os.environ.items()
    if name in check_shard.SAFE_ENV or name == "WEFT_SHARD_ORACLE_BASE"}, clear=True)


def setUpModule():
    _HERMETIC_ENVIRON.start()


def tearDownModule():
    _HERMETIC_ENVIRON.stop()


class CoverageTests(unittest.TestCase):
    def test_exactly_one_owner(self):
        target = "target vet"
        package = "test parallel . example.test/root/unit"
        controls = [[target], [package]]
        cases = (
            ("missing target", [[], [package]], "missing", target),
            ("duplicate target", [[target], [package, target]], "duplicate", target),
            ("missing package", [[target], []], "missing", package),
            ("duplicate package", [[target, package], [package]], "duplicate", package),
            ("substituted package", [[target], ["test parallel . example.test/other"]],
             "unexpected", "example.test/other"),
        )
        for name, shards, reason, work in cases:
            with self.subTest(name=name):
                with self.assertRaisesRegex(inventory.Refusal, reason + ".*" + work):
                    inventory.verify_assignments(set(controls[0] + controls[1]), shards)
        inventory.verify_assignments(set(controls[0] + controls[1]), controls)


ROOT = inventory.canonical_path(Path(__file__)).parents[2]


def put(root, name, content):
    path = root / name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content)
    return path


class InventoryTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = inventory.canonical_path(temporary.name)
        self.env = dict(os.environ, GOWORK=str(self.root / "go.work"), GOENV="off", GOFLAGS="")
        self.makefile = put(self.root, "Makefile", (ROOT / "Makefile").read_text())
        script = "internal/scripts/go-work-modules"
        (self.root / script).parent.mkdir(parents=True)
        shutil.copy2(ROOT / script, self.root / script)
        pin = (ROOT / "go.work").read_text().split("use (", 1)[0]
        put(self.root, "go.work", pin + "use (\n .\n ./nested\n)\n")
        put(self.root, "go.mod", "module example.test/root\n\n" + pin)
        put(self.root, "nested/go.mod", "module example.test/nested\n\n" + pin)
        self.packages = {
            "internal/app": "app",
            "internal/plugin": "plugin",
            "test/e2e": "e2e",
            "test/integration": "integration",
            "plugins/weft-local/model": "model",
            "plain": "plain",
            "nested": "nested",
        }
        for directory, package in self.packages.items():
            put(self.root, directory + "/code.go", f"package {package}\n")
            put(self.root, directory + "/code_test.go",
                f"package {package}\nimport \"testing\"\nfunc TestFixture(t *testing.T) {{}}\n")
        put(self.root, "without_test/code.go", "package without_test\n")

    def workload(self):
        return inventory.build_workload(self.root, self.env)

    def test_shard_root_test_flags_match_plain(self):
        parallel = "example.test/root/plain"
        serial = "example.test/root/test/e2e"
        common = ["make", "-n", "--no-print-directory", "VERSION=0.0.0-dev",
                  f"TIMING_SENSITIVE_PKGS={serial}"]
        traces = [
            inventory.query([*common, goal, *overrides], self.root, self.env)
            for goal, overrides in (
                ("test", []),
                (inventory.ROOT_TEST, [f"CHECK_SHARD_PARALLEL={parallel}",
                                       f"CHECK_SHARD_SERIAL={serial}"]),
            )
        ]

        def command(trace, marker):
            lines = [line[line.index(marker):] for line in trace.splitlines() if marker in line]
            self.assertEqual(len(lines), 1, trace)
            return shlex.split(lines[0].partition(" ) || ")[0])

        plain, shard = [command(trace, "go run ./tools/cli-test-build-context") for trace in traces]
        self.assertEqual((plain[-1], shard[-1]), ("$parallel_pkgs", parallel))
        self.assertIn("-count=1", plain)
        for leg, commands in (
            ("parallel", (plain[:-1], shard[:-1])),
            ("serialized", tuple(command(trace, "go run ./tools/e2e-test run") for trace in traces)),
        ):
            with self.subTest(leg=leg):
                self.assertEqual(*commands)
        self.assert_worker_wrapper_matches_plain()

    def assert_worker_wrapper_matches_plain(self):
        recipe = inventory.rule_for(inventory.database(self.root, self.env, "check-full"), "check-full").recipe
        put(self.root, "Makefile", "check-full:\n" + "".join("\t" + line + "\n" for line in recipe)
            + ".PHONY: check-full check-full-impl\ncheck-full-impl:\n\t@sh fixture-command\n")
        shutil.copytree(ROOT / "tools/check-runtime-isolation",
                        self.root / "tools/check-runtime-isolation", dirs_exist_ok=True)
        for name, content in (
                ("internal/scripts/check-build-toolchain", "#!/bin/sh\nexit 0\n"),
                ("internal/scripts/check-lock", '#!/bin/sh\nshift\nexec "$@"\n'),
                ("bin/flock", "#!/bin/sh\nexit 0\n"),
                ("bin/make", '#!/bin/sh\nexec sh fixture-command\n')):
            put(self.root, name, content).chmod(0o700)
        put(self.root, "fixture-command",
            'test -f "$GO_WEFT_TEST_WORKER_GUARD" || exit 4\n'
            'test -z "${GO_WEFT_TEST_WORKER_GUARD_RESULT+x}" || exit 5\n'
            'printf "%s\\n" GO_WEFT_TEST_WORKER_GUARD > "$TRACE_ENV"\n')
        put(self.root, "tools/check-cpu-budget/run",
            'printf "%s\\n" "$1" "$2" "$3" "$4" "$5" > "$TRACE_ARGV"\nexec "$@"\n')
        with tempfile.TemporaryDirectory() as temporary:
            evidence = inventory.canonical_path(temporary)
            wrapper_trace, env_trace = evidence / "argv", evidence / "env"
            real_make = shutil.which("make")
            environment = dict(self.env, PATH=f"{self.root / 'bin'}{os.pathsep}{self.env['PATH']}",
                               TRACE_ARGV=str(wrapper_trace), TRACE_ENV=str(env_trace))
            plain = []
            for unlocked in ("", "1"):
                result = subprocess.run([real_make, "--no-print-directory", "check-full"],
                                        cwd=self.root, env=dict(environment, WEFT_CHECK_NO_LOCK=unlocked),
                                        text=True, capture_output=True, timeout=15)
                self.assertEqual(result.returncode, 0, result.stderr)
                plain.append((wrapper_trace.read_text().splitlines(), env_trace.read_text()))
            manifest, _, _ = receipt_fixture()
            for shard in manifest["workload"]["shards"]:
                shard.update(goals=["vet"], parallel=[], serial=[])
            manifest_path = evidence / "manifest.json"
            raw = inventory.canonical(manifest)
            manifest_path.write_bytes(raw)
            for index in (0, 1):
                observed = evidence / f"main-{index}.json"
                env_trace.unlink()
                with patch.dict(os.environ, environment), \
                     patch.object(check_shard, "go_profile", return_value=manifest["profile"]), \
                     patch.object(check_shard, "checkout", return_value=manifest["tree"]):
                    rc = check_shard.child_phase(
                        ["_make", index, inventory.digest(raw), manifest_path, observed], self.root)
                self.assertEqual(rc, 0)
                result = check_shard.read_object(observed)
                self.assertEqual(result["argv"],
                                 check_shard.make_command(manifest["workload"]["shards"][index]))
                self.assertEqual(plain, [(result["wrapper"], env_trace.read_text())] * 2)

    def test_symlinked_checkout_has_identical_inventory_and_commands(self):
        canonical = self.root.resolve(strict=True)
        with tempfile.TemporaryDirectory() as directory:
            link = Path(directory) / "linked-parent"
            link.symlink_to(canonical.parent, target_is_directory=True)
            alias = link / canonical.name
            self.assertNotEqual(alias, canonical)
            self.assertTrue(alias.samefile(canonical))
            env = dict(self.env, GOWORK=str(canonical / "go.work"))
            linked_env = dict(env, GOWORK=str(alias / "go.work"))
            self.assertEqual(inventory.build_workload(canonical, env),
                             inventory.build_workload(alias, linked_env))
            dry_run = ["make", "-n", "--no-print-directory", inventory.ROOT_TEST,
                       "CHECK_SHARD_PARALLEL=example.test/root/plain",
                       "CHECK_SHARD_SERIAL=example.test/root/test/e2e"]
            self.assertEqual(inventory.query(dry_run, canonical, env),
                             inventory.query(dry_run, alias, linked_env))
            self.assertEqual(inventory.read_selectors(canonical, env, "check-full-impl"),
                             inventory.read_selectors(alias, linked_env, "check-full-impl"))

    def test_serial_template_override_refuses(self):
        selectors = inventory.read_selectors(self.root, self.env, "check-full-impl")
        command = selectors["serial_template"].replace("-parallel=1", "-parallel=2")
        with self.assertRaisesRegex(inventory.Refusal, "unsupported serialized test command"):
            inventory.read_selectors(self.root, self.env, "check-full-impl",
                                     [f"test_serial_command={command}"])
        with patch.dict(os.environ, {"test_serial_command": command}):
            with self.assertRaisesRegex(inventory.Refusal, "refuses override test_serial_command"):
                check_shard.environment(self.root)

    def test_canonical_path_allows_only_missing_tail(self):
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            alias = fixture / "alias"
            alias.symlink_to(self.root, target_is_directory=True)
            tail = Path("missing-parent/receipt.json")
            self.assertEqual(inventory.canonical_path(alias / tail), self.root / tail)
            with self.assertRaisesRegex(inventory.Refusal, "evidence must be outside"):
                check_shard.outside(self.root, alias / tail)
            loop = fixture / "loop"
            loop.symlink_to(loop.name)
            for path in (loop / tail, self.makefile / tail):
                with self.subTest(path=path.name):
                    with self.assertRaisesRegex(inventory.Refusal, "cannot resolve"):
                        inventory.canonical_path(path)

    def test_ordinary_target_and_package_automatically_enter_manifest(self):
        make = self.makefile.read_text().replace(
            "\tgo-work-modules-selftest\n", "\tfixture-new-guard \\\n\tgo-work-modules-selftest\n")
        self.makefile.write_text(make + "\n.PHONY: fixture-new-guard\nfixture-new-guard:\n\t@:\n")
        put(self.root, "fresh/new.go", "package fresh\n")
        plan = self.workload()
        ids = set(plan["work"])
        self.assertIn("target fixture-new-guard", ids)
        self.assertIn("test parallel . example.test/root/fresh", ids)
        self.assertIn("test parallel . example.test/root/without_test", ids)
        self.assertIn("test integration . example.test/root/test/integration", ids)
        # The parity tests run once, inside make test; the split projects no second parity run.
        self.assertFalse([i for i in ids if i.startswith("test parity ")])
        inventory.verify_assignments(ids, [shard["work"] for shard in plan["shards"]])
        guard = "verify-test-worker-keychain"
        self.assertEqual(plan["work"][f"target {guard}"], {"target": guard})
        self.assertEqual([shard["id"] for shard in plan["shards"]
                          if f"target {guard}" in shard["work"]], [0])
        self.assertEqual([shard["id"] for shard in plan["shards"]
                          if guard in shard["goals"]], [0])

    def test_changed_plain_root_recipe_refuses(self):
        before = self.makefile.read_text()
        changed = before.replace(
            "$(call test_parallel_packages,$(ROOT_TEST_FLAGS)$(check_skip_flag),$(check_default_packages),bounded)",
            ":")
        self.assertNotEqual(before, changed)
        self.makefile.write_text(changed)
        with self.assertRaisesRegex(inventory.Refusal, "unsupported Make recipe for test$"):
            self.workload()

    def test_missing_cpu_wrapper_refuses(self):
        original = self.makefile.read_text()
        self.makefile.write_text(original.replace("bounded,$(3)),sh tools/check-cpu-budget/run ", "bounded,$(3)),"))
        with self.assertRaisesRegex(inventory.Refusal, "unsupported CPU-bounded test command template"):
            self.workload()

    def test_removed_plain_worker_wrapper_refuses_old_recipe(self):
        original = self.makefile.read_text()
        wrapper = shlex.join(check_shard.WORKER_WRAPPER) + " "
        self.assertEqual(original.count(wrapper), 3)
        self.makefile.write_text(original.replace(wrapper, "", 2))
        with self.assertRaisesRegex(inventory.Refusal, "unsupported Make recipe for check"):
            self.workload()

    def test_unsupported_shared_root_flags_refuse(self):
        with self.assertRaisesRegex(inventory.Refusal, "unsupported root test flags"):
            inventory.read_selectors(self.root, self.env, "check-full-impl", ["ROOT_TEST_FLAGS=-short"])

    def test_full_graph_leaking_past_inventory_refuses(self):
        with self.makefile.open("a") as output:
            output.write("\ncheck-full-impl: fixture-hidden\nfixture-hidden:\n\t@:\n")
        with self.assertRaisesRegex(inventory.Refusal, "check-full-impl.*fixture-hidden"):
            self.workload()

    def test_outer_check_goal_cannot_hide_its_own_prerequisite(self):
        with self.makefile.open("a") as output:
            output.write("\nifeq ($(MAKECMDGOALS),check-full)\n"
                         "check-full: fixture-outer-only\n"
                         "fixture-outer-only:\n\t@:\nendif\n")
        with self.assertRaisesRegex(inventory.Refusal, "check.*fixture-outer-only"):
            self.workload()

    def test_private_recipe_cannot_drop_package_leg(self):
        self.makefile.write_text(self.makefile.read_text().replace(
            '$(call test_serial_command,,$(CHECK_SHARD_SERIAL))', ':'))
        with self.assertRaisesRegex(inventory.Refusal, "unsupported Make recipe.*check-shard-root-test"):
            self.workload()

    def test_shared_runner_cannot_drop_package_leg(self):
        before = self.makefile.read_text()
        changed = before.replace("( $(2) \\", "( : \\")
        self.assertNotEqual(before, changed)
        self.makefile.write_text(changed)
        with self.assertRaisesRegex(inventory.Refusal, "unsupported root test leg runner"):
            self.workload()

    def test_private_make_passes_exact_packages_and_propagates_failure(self):
        trace = self.root / "child-trace"
        fake_go = put(self.root, "bin/go",
                      '#!/bin/sh\nprintf "%s\\n" "$*" >> "$FIXTURE_TRACE"\n'
                      'case "$*" in *fixture.fail*) exit 9;; esac\n')
        fake_go.chmod(0o700)
        guard = put(self.root, "internal/scripts/check-build-toolchain", "#!/bin/sh\nexit 0\n")
        guard.chmod(0o700)
        put(self.root, "internal/scripts/development-go-build", "exit 0\n")
        put(self.root, "internal/scripts/go-cache-trim-preflight", "#!/bin/sh\nexit 0\n").chmod(0o700)
        with self.makefile.open("a") as output:
            output.write('\n.PHONY: trace-opaque\ntrace-opaque:\n\t@echo opaque >> "$$FIXTURE_TRACE"\n')
        env = dict(self.env, PATH=f"{fake_go.parent}{os.pathsep}{self.env['PATH']}",
                   FIXTURE_TRACE=str(trace))
        shard = {"goals": ["trace-opaque", inventory.ROOT_TEST],
                 "parallel": ["example.test/root/plain"],
                 "serial": ["example.test/root/test/e2e"]}
        for fail in (None, "parallel", "serial"):
            with self.subTest(fail=fail):
                trace.unlink(missing_ok=True)
                fixture = copy.deepcopy(shard)
                if fail is not None:
                    fixture[fail][0] = "example.test/fixture.fail"
                completed = subprocess.run(check_shard.make_command(fixture), cwd=self.root,
                                           env=env, text=True, capture_output=True)
                self.assertEqual(completed.returncode, 2 if fail else 0, completed.stderr)
                lines = trace.read_text().splitlines()
                self.assertEqual(lines, [
                    "opaque",
                    "run ./tools/cli-test-build-context -- test -timeout=10m -count=1 "
                    + fixture["parallel"][0],
                    'run ./tools/e2e-test run -timeout=15m -count=1 -p=1 -parallel=1 '
                    + fixture["serial"][0],
                ])

    def test_new_e2e_package_is_assigned_once(self):
        before = self.workload()
        put(self.root, "test/e2e/peer/code_test.go",
            'package peer_test\nimport "testing"\nfunc TestPeer(t *testing.T) {}\n')
        after = self.workload()
        peer = "example.test/root/test/e2e/peer"
        identity = f"test serial . {peer}"
        self.assertEqual(set(after["work"]) - set(before["work"]), {identity})
        self.assertEqual(after["work"][identity]["test_package_count"], 1)
        self.assertEqual(sum(peer in shard["serial"] for shard in after["shards"]), 1)
        inventory.verify_assignments(after["work"], [shard["work"] for shard in after["shards"]])

    def test_selector_gap_refuses(self):
        make = self.makefile.read_text().replace(
            "TIMING_SENSITIVE_PKGS := ", "TIMING_SENSITIVE_PKGS := ./plain ")
        self.makefile.write_text(make)
        with self.assertRaisesRegex(inventory.Refusal, "overlap.*example.test/root/plain"):
            self.workload()

    def test_staged_artifact_is_local_evidence(self):
        relative = "internal/plugin/bundled/staged/weft-local/bin/"
        put(self.root, "internal/plugin/bundled/bundle.go",
            'package bundled\nimport "embed"\n//go:embed staged\nvar files embed.FS\n')
        put(self.root, relative + "weft-local.placeholder", "fixture placeholder\n")
        before = self.workload()
        put(self.root, relative + "weft-local", "fixture staged build output\n")
        self.assertEqual(before, self.workload())

    def test_placement_counts_test_bearing_invocations(self):
        plan = self.workload()
        self.assertEqual(plan, self.workload())
        self.assertEqual((plan["timeout"], plan["serial_timeout"]), ("10m", "15m"))
        self.assertIn(inventory.CACHE_TRIM, plan["setup"])
        self.assertNotIn("target " + inventory.CACHE_TRIM, plan["work"])
        self.assertEqual(plan["work"]["test parallel . example.test/root/without_test"]
                         ["test_package_count"], 0)
        for shard in plan["shards"]:
            assigned = (plan["work"][identity] for identity in shard["work"])
            self.assertEqual(shard["test_package_count"], sum(
                row.get("test_package_count", 0) for row in assigned))
        self.assertEqual(sum(shard["test_package_count"] for shard in plan["shards"]), 8)


def receipt_fixture():
    work = ["target vet", "test parallel . example.test/root/plain"]
    manifest = {
        "commit": "1" * 40, "tree": "2" * 40,
        "profile": {"toolchain": "go1.27.3", "go_sha256": "3" * 64,
                    "compile_sha256": "4" * 64, "goos": "darwin", "goarch": "arm64"},
        "workload": {
            "work": {key: {} for key in work},
            "shards": [{"id": i, "work": [key]} for i, key in enumerate(work)],
        },
    }
    request = {
        "version": 1, "kind": "split-check-request", "run": "5" * 32,
        "commit": manifest["commit"], "manifest": inventory.digest(inventory.canonical(manifest)),
        "hosts": ["test-shard-0", "test-shard-1"], "admissions": [None, None],
    }
    stat = {"start": "2026-01-01T00:00:00Z", "end": "2026-01-01T00:00:01Z",
            "wall_ms": 1000, "rc": 0, "log": "build.log"}
    receipt = {
        "version": 1, "kind": "split-check-main", "shard": 1,
        "run": request["run"], "manifest": request["manifest"], "commit": manifest["commit"],
        "tree": manifest["tree"], "profile": manifest["profile"], "host": request["hosts"][1],
        "plan": inventory.digest(inventory.canonical(manifest["workload"]["shards"][1])),
        "work": [work[1]], "build": stat, "checked": {**stat, "log": "main.log"},
        "command_rc": 0, "keychain_guard_rc": 0, "worktree": str(Path(tempfile.gettempdir())),
        "artifacts": {x: "6" * 64 for x in check_shard.BUILD_OUTPUTS},
    }
    return manifest, request, receipt


class HostProfileTests(unittest.TestCase):
    def darwin_profile(self, goarch="arm64", hostarch="arm64", goos="darwin"):
        data = dict.fromkeys(check_shard.PROFILE_KEYS, "")
        data.update(GOOS=goos, GOARCH=goarch, GOHOSTOS="darwin", GOHOSTARCH=hostarch,
                    GOWORK=str(ROOT / "go.work"), GOVERSION="go1.27.3")
        commands = {
            ("go", "env", "-json", *check_shard.PROFILE_KEYS): json.dumps(data),
            check_shard.PIN_QUERY: "toolchain go1.27.3\n",
            ("make", "--version"): "GNU Make 3.81\n",
            ("/usr/bin/arch", "-arm64", "-x86_64", "/usr/bin/uname", "-m"): "arm64\n",
        }
        with patch("platform.machine", return_value="x86_64"), \
                patch("os.uname", return_value=SimpleNamespace(machine="x86_64")), \
                patch.object(sys, "platform", "darwin"), \
                patch.object(check_shard, "query", side_effect=lambda argv, *_: commands[tuple(argv)]), \
                patch.object(check_shard, "file_digest", return_value="a" * 64):
            return check_shard.go_profile(ROOT, {})

    def test_translated_interpreter_accepts_native_arm64_go(self):
        profile = self.darwin_profile()
        self.assertEqual((profile["goos"], profile["goarch"]), ("darwin", "arm64"))

    def test_native_host_refuses_foreign_go_platform(self):
        for goos, goarch, hostarch in (
            ("darwin", "amd64", "arm64"),
            ("darwin", "amd64", "amd64"),
            ("linux", "arm64", "arm64"),
        ):
            with self.subTest(goos=goos, goarch=goarch, hostarch=hostarch):
                with self.assertRaisesRegex(inventory.Refusal, "unsupported non-native GOOS/GOARCH"):
                    self.darwin_profile(goarch, hostarch, goos)


class VerdictTests(unittest.TestCase):
    def test_main_receipt_refusals(self):
        manifest, request, control = receipt_fixture()
        mutations = (
            ("failed", ("checked", "rc"), 1, "failed"),
            ("inner failed", ("command_rc",), 1, "failed"),
            ("worker attempt", ("keychain_guard_rc",), 1, "keychain guard rc=1"),
            ("worker invalid", ("keychain_guard_rc",), True, "invalid worker-keychain"),
            ("worker setup failed", ("keychain_guard_rc",), 2, "keychain guard rc=2"),
            ("commit", ("commit",), "a" * 40, "commit"),
            ("toolchain", ("profile", "toolchain"), "go1.26.3", "toolchain"),
            ("compiler", ("profile", "compile_sha256"), "7" * 64, "toolchain"),
            ("os", ("profile", "goos"), "linux", "GOOS"),
            ("arch", ("profile", "goarch"), "amd64", "GOARCH"),
            ("manifest", ("manifest",), "8" * 64, "manifest"),
            ("stale", ("run",), "9" * 32, "run"),
            ("host", ("host",), "test-shard-0", "host"),
            ("shard", ("shard",), 0, "shard"),
            ("work gap", ("work",), [], "work"),
        )
        for name, path, value, reason in mutations:
            with self.subTest(name=name):
                changed = copy.deepcopy(control)
                node = changed if len(path) == 1 else changed[path[0]]
                node[path[-1]] = value
                with self.assertRaisesRegex(inventory.Refusal, reason):
                    check_shard.validate_main(changed, manifest, request, 1)
        check_shard.validate_main(control, manifest, request, 1)
        without = dict(control)
        del without["keychain_guard_rc"]
        with self.assertRaises(inventory.Refusal):
            check_shard.validate_main(without, manifest, request, 1)

    def test_pair_and_finish_must_match(self):
        manifest, request, main_1 = receipt_fixture()
        finish_work = ["target test"]
        manifest["workload"]["work"].update({identity: {} for identity in finish_work})
        assignment = manifest["workload"]["shards"][0]
        assignment["work"] = sorted(assignment["work"] + finish_work)
        request["manifest"] = inventory.digest(inventory.canonical(manifest))
        main_1["manifest"] = request["manifest"]
        main_0 = {
            **main_1, **check_shard.common_identity(manifest, request, 0),
            "work": check_shard.main_work(manifest, 0),
        }
        finish = {
            **check_shard.common_identity(manifest, request, 0), "kind": "split-check-finish",
            "profile": manifest["profile"], "work": sorted(finish_work),
            "receipts": [inventory.digest(inventory.canonical(main)) for main in (main_0, main_1)],
        }
        results = [check_shard.result_envelope(main_0, finish), check_shard.result_envelope(main_1)]
        check_shard.verify_results(results, manifest, request)
        with tempfile.TemporaryDirectory() as directory:
            scratch = inventory.canonical_path(directory)
            root = scratch / "checkout"
            args = SimpleNamespace(evidence=scratch / "evidence")
            local_main = {**main_0, "worktree": str(root)}
            with patch.object(check_shard, "require_host"), \
                 patch.object(check_shard, "build_artifacts", return_value=main_0["artifacts"]), \
                 patch.object(check_shard, "go_profile", return_value=manifest["profile"]), \
                 patch.object(check_shard, "checkout", side_effect=["wrong tree", manifest["tree"]]), \
                 patch.object(check_shard, "phase_command") as execute:
                with self.assertRaisesRegex(inventory.Refusal, "checkout tree changed"):
                    check_shard.finish_shard(args, root, os.environ, manifest, request, local_main, results[1])
                self.assertFalse(args.evidence.exists())
                check_shard.finish_shard(args, root, os.environ, manifest, request, local_main, results[1])
                execute.assert_not_called()
            terminal = check_shard.read_object(args.evidence / "shard-0.json")
            check_shard.verify_results([terminal, results[1]], manifest, request)
        with self.assertRaisesRegex(inventory.Refusal, "exactly two"):
            check_shard.verify_results(results[:1], manifest, request)
        with self.assertRaisesRegex(inventory.Refusal, "shard"):
            check_shard.verify_results([results[0], results[0]], manifest, request)
        for index in (0, 1):
            bad = copy.deepcopy(results)
            bad[index]["main"]["keychain_guard_rc"] = 1
            with self.assertRaisesRegex(inventory.Refusal, "keychain guard rc=1") as failure:
                check_shard.verify_results(bad, manifest, request)
            self.assertEqual(failure.exception.status, 1)
        missing = copy.deepcopy(results)
        del missing[0]["finish"]["receipts"]
        with self.assertRaises(inventory.Refusal):
            check_shard.verify_results(missing, manifest, request)
        mutations = (("receipts", ["7" * 64, "8" * 64], "different main receipts"),
                     ("checked", main_0["checked"], "finish receipt"),
                     ("work", [], "missing or unexpected work"))
        for field, value, reason in mutations:
            with self.subTest(field=field):
                bad = copy.deepcopy(results)
                bad[0]["finish"][field] = value
                with self.assertRaisesRegex(inventory.Refusal, reason):
                    check_shard.verify_results(bad, manifest, request)

    def test_wrapped_isolation_failure_is_preserved(self):
        manifest, _, _ = receipt_fixture()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            shard = manifest["workload"]["shards"][0]
            shard.update(goals=["vet"], parallel=[], serial=[])
            argv = check_shard.make_command(shard)
            observation = {"command_rc": 0, "keychain_guard_rc": 0,
                           "profile": manifest["profile"], "argv": argv,
                           "wrapper": list(check_shard.WORKER_WRAPPER)}
            payload = inventory.canonical(observation).decode()
            put(root, "tools/check-runtime-isolation/run-isolated",
                '# Simulate an inner rc 0 followed by a real wrapper refusal.\n'
                'from pathlib import Path\nimport sys\n'
                f'Path(sys.argv[-1]).write_text({payload!r})\n'
                'print("fixture isolation refusal")\nsys.exit(2)\n')
            artifacts = root / "evidence"
            artifacts.mkdir()
            result, command_rc, guard_rc, profile = check_shard.phase_command(
                root, os.environ, root / "manifest.json", manifest, artifacts, 0)
            self.assertEqual((result["rc"], command_rc, guard_rc), (2, 0, 0))
            self.assertEqual(profile, manifest["profile"])
            self.assertIn("fixture isolation refusal", (artifacts / "main.log").read_text())

    def test_real_worker_guard_rejects_successful_make_on_both_shards(self):
        manifest, _, _ = receipt_fixture()
        with tempfile.TemporaryDirectory() as directory:
            scratch = inventory.canonical_path(directory)
            root = scratch / "checkout"
            shutil.copytree(ROOT / "tools/check-runtime-isolation",
                            root / "tools/check-runtime-isolation")
            fake_make = put(root, "bin/make",
                '#!/bin/sh\n'
                'test -z "${GO_WEFT_TEST_WORKER_GUARD_RESULT+x}" || exit 8\n'
                'test -n "$GO_WEFT_TEST_WORKER_GUARD" || exit 0\n'
                'printf \'%s\\n\' \'{"diagnostic":"worker_test_system_keychain_attempt",'
                '"pid":1,"operation":"Set","service":"weft-worker","account_class":"probe"}\' '
                '>> "$GO_WEFT_TEST_WORKER_GUARD"\n')
            fake_make.chmod(0o700)
            for shard in manifest["workload"]["shards"]:
                shard.update(goals=["vet"], parallel=[], serial=[])
            manifest_path = scratch / "manifest.json"
            manifest_path.write_bytes(inventory.canonical(manifest))
            digest = inventory.digest(inventory.canonical(manifest))
            env = {"PATH": f"{fake_make.parent}{os.pathsep}{os.environ['PATH']}"}
            for index in (0, 1):
                with self.subTest(index=index):
                    output = scratch / f"main-{index}.json"
                    with patch.dict(os.environ, env), \
                         patch.object(check_shard, "go_profile", return_value=manifest["profile"]), \
                         patch.object(check_shard, "checkout", return_value=manifest["tree"]):
                        rc = check_shard.child_phase(
                            ["_make", index, digest, manifest_path, output], root)
                    self.assertEqual(rc, 1)
                    checked = check_shard.read_object(output)
                    self.assertEqual((checked["command_rc"], checked["keychain_guard_rc"]), (0, 1))
                    self.assertEqual(checked["argv"],
                                     check_shard.make_command(manifest["workload"]["shards"][index]))

    def test_checked_phase_matches_plain_goenv(self):
        manifest, _, _ = receipt_fixture()
        with tempfile.TemporaryDirectory() as directory:
            root = inventory.canonical_path(directory)
            checker = put(root, "tools/check-runtime-isolation/check.py",
                          'import os\n'
                          'print("GOENV=" + os.environ.get("GOENV", "<unset>"), flush=True)\n'
                          'raise SystemExit(9)\n')
            runner = checker.with_name("run-isolated")
            shutil.copyfile(ROOT / "tools/check-runtime-isolation/run-isolated", runner)
            with patch.dict(os.environ, {"PATH": os.environ["PATH"]}, clear=True):
                shard_env = check_shard.environment(root)
            shard_env["HOME"] = str(root / "original-home")
            plain_env = dict(shard_env)
            plain_env.pop("GOENV", None)
            plain = subprocess.run(
                [sys.executable, "-B", str(runner), str(root / "homes.noindex/plain"), "make", "check"],
                cwd=root, env=plain_env, capture_output=True, text=True)
            self.assertEqual(plain.returncode, 9, plain.stderr)
            self.assertEqual(plain.stdout, "GOENV=<unset>\n")
            evidence = root / "evidence"
            evidence.mkdir()
            check_shard.phase_command(root, shard_env, root / "manifest.json", manifest,
                                      evidence, 0)
            lines = (evidence / "main.log").read_text().splitlines()
            self.assertEqual([line for line in lines if line.startswith("GOENV=")],
                             plain.stdout.splitlines())

    def test_linux_without_operator_admission_refuses(self):
        manifest, request, _ = receipt_fixture()
        manifest["profile"]["goos"] = "linux"
        request["manifest"] = inventory.digest(inventory.canonical(manifest))
        with self.assertRaisesRegex(inventory.Refusal, "Linux gate host.*no post-fix admission"):
            check_shard.validate_request(request, manifest, ROOT, os.environ)

    def test_finish_and_combine_missing_receipt_refuse_without_a_peer(self):
        cli = ROOT / "tools/check-shard/check_shard.py"
        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            manifest = base / "manifest.json"
            request = base / "request.json"
            missing = base / "missing-peer.json"
            partial = put(base, "partial-peer.json", '{"checked":')
            unreadable = base / "not-a-regular-receipt"
            unreadable.mkdir()
            pipe = base / "unopened-peer-fifo"
            os.mkfifo(pipe)
            empty = put(base, "empty-result.json", "{}")
            for peer in (missing, partial, unreadable, pipe, empty):
                for op, args in (
                    ("finish", ["--evidence", str(base), "--peer-shard", str(peer)]),
                    ("combine", ["--shard-0", str(peer), "--shard-1", str(peer)]),
                ):
                    with self.subTest(peer=peer.name, op=op):
                        result = subprocess.run([
                            sys.executable, "-B", str(cli), op, "--commit", "1" * 40,
                            "--manifest", str(manifest), "--request", str(request), *args,
                        ], capture_output=True, text=True, timeout=2)
                        self.assertEqual(result.returncode, 2, result.stderr)
                        self.assertIn(peer.name, result.stderr)


class EnvironmentTests(unittest.TestCase):
    def test_host_cpu_slot_setting_reaches_the_limiter(self):
        # The limiter refuses a check whose slot count differs from the host's.
        with tempfile.TemporaryDirectory() as directory:
            root = inventory.canonical_path(directory)
            with patch.dict(os.environ, {"PATH": os.environ["PATH"], "WEFT_CHECK_CPU_SLOTS": "3"},
                            clear=True):
                env = check_shard.environment(root)
        self.assertEqual(env.get("WEFT_CHECK_CPU_SLOTS"), "3")


class PlainCheckOracle(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = inventory.canonical_path(scratch.name)
        self.env = {key: value for key, value in os.environ.items()
                    if not key.startswith("MAKE") and key not in ("GOFLAGS", "MFLAGS",
                                                                   "WEFT_CHECK_NO_LOCK")}
        base = os.environ.get("WEFT_SHARD_ORACLE_BASE")
        self.before = subprocess.check_output(
            ["git", "show", f"{base}:Makefile"], cwd=ROOT, text=True) if base else None
        self.after = (ROOT / "Makefile").read_text()

    def selection_trace(self, makefile, public="check-full", private="check-full-impl"):
        put(self.root, "Makefile", makefile)
        graph = inventory.database(self.root, self.env, private)
        work = inventory.build_graph(graph, private)
        work["gate-impl"] = work.pop(private)
        # Query only the expanded commands of the known compound targets. The
        # print-only goal has no route to the real check or its selftests.
        probe = ".PHONY: __weft_trace\n__weft_trace: " + " ".join(
            inventory.SUITES) + "\n"
        trace = inventory.query(["make", "-n", "--no-print-directory", "-f", "Makefile",
                                 "-f", "-", "__weft_trace"],
                                self.root, self.env, probe)
        return graph[public], work, trace

    def check_trace(self, wrapper, public, private, pin_rc, suite_rc):
        projected = (f"{public}: \n" + "".join("\t" + line + "\n" for line in wrapper.recipe)
                     + f".PHONY: {public} {private} fixture-suite\n"
                     + f"{private}: fixture-suite\nfixture-suite:\n"
                     + '\t@echo suite; exit "$$ORACLE_SUITE_RC"\n')
        put(self.root, "Makefile", projected)
        preflight = put(self.root, "internal/scripts/check-build-toolchain",
                        '#!/bin/sh\necho pin; exit "$ORACLE_PIN_RC"\n')
        lock = put(self.root, "internal/scripts/check-lock",
                   '#!/bin/sh\necho lock; shift; exec "$@"\n')
        put(self.root, "tools/check-cpu-budget/run", 'echo cpu; exec "$@"\n')
        flock = put(self.root, "bin/flock", '#!/bin/sh\nexit 0\n')
        for script in (preflight, lock, flock):
            script.chmod(0o700)
        shutil.copytree(ROOT / "tools/check-runtime-isolation",
                        self.root / "tools/check-runtime-isolation", dirs_exist_ok=True)
        env = dict(self.env, PATH=f"{flock.parent}{os.pathsep}{self.env['PATH']}",
                   ORACLE_PIN_RC=str(pin_rc), ORACLE_SUITE_RC=str(suite_rc))
        # The public goals here are disposable stand-ins. The only
        # real recipe is the wrapper copied out of the read-only database.
        result = subprocess.run(["make", "--no-print-directory", public], cwd=self.root,
                                env=env, text=True, capture_output=True)
        return result.returncode, result.stdout

    def test_full_graph_commands_and_status_match_baseline(self):
        if self.before is None:
            self.skipTest("set WEFT_SHARD_ORACLE_BASE to the pre-split gate commit")
        old = ("check", "check-impl")
        full = ("check-full", "check-full-impl")
        before, old_graph, old_commands = self.selection_trace(self.before, *old)
        after, new_graph, new_commands = self.selection_trace(self.after, *full)
        self.assertEqual(old_graph.keys(), new_graph.keys())
        for name, original in old_graph.items():
            current = new_graph[name]
            self.assertEqual((original.normal, set(original.order), original.phony),
                             (current.normal, set(current.order), current.phony), name)
        self.assertEqual(old_commands, new_commands)
        self.assertEqual(before.edges(), after.edges())
        for pin, suite, trace in ((0, 0, "pin\nlock\ncpu\nsuite\n"),
                                  (7, 0, "pin\n"),
                                  (0, 9, "pin\nlock\ncpu\nsuite\n")):
            with self.subTest(pin_rc=pin, suite_rc=suite):
                self.assertEqual(self.check_trace(before, *old, pin, suite),
                                 self.check_trace(after, *full, pin, suite))
                self.assertEqual(self.check_trace(after, *full, pin, suite),
                                 (2 if pin or suite else 0, trace))

    def test_oracle_detects_changed_work(self):
        _, _, original = self.selection_trace(self.after)
        changed = self.after.replace("$(NESTED_TEST_PATTERN) ) || exit 1;",
                                     "$(NESTED_TEST_PATTERN) -short ) || exit 1;")
        self.assertNotEqual(changed, self.after, "mutation did not apply")
        _, _, mutant = self.selection_trace(changed)
        self.assertNotEqual(original, mutant)

    def test_operator_handoff_documents_no_peer_wait(self):
        path = ROOT / "docs/architecture/check-shards.md"
        self.assertTrue(path.is_file(), f"missing operator handoff {path.name}")
        doc = path.read_text()
        self.assertIn("never wait or poll", doc)
        self.assertIn("exit status 2", doc)
        self.assertIn("WEFT_SHARD_ORACLE_BASE", doc)
        self.assertIn("GOFLAGS=-count=1", doc)


if __name__ == "__main__":
    unittest.main()
