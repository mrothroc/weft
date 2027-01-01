"""Check gate selection against disposable Git repositories."""
from dataclasses import replace
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import unittest


TOOLS = Path(__file__).resolve().parent
REPO = TOOLS.parents[1]
REGISTRY = "tools/check-selection/suites.json"
SELECTOR = "tools/check-selection/select_suites.py"
SKIP = "^TestAUCapstone$/^freshness$/^(replacement|missing)$"
ENGINE_MUTATIONS = "^TestEngineResolutionGuardMutations$"
FULL_ONLY_GATES = {"verify-ineffassign", "verify-ineffassign-selftest"}
LIVE_CHECKS = {
    "check-run-binding-guard": ("./tools/verify-module-selfcontained", {
        "TestNoStructEqualityOnRunBindings",
    }),
    "check-makefile-test-guards": ("./internal/scripts", {
        "TestGateTestInvocationsAreUncached",
        "TestGoCacheTrimPreflightOrdersEveryToolchainGate",
        "TestMakeTestRunsBothLegs",
    }),
}

# Share the deploy gate's read-only Make graph query.
sys.path.insert(0, str(REPO / "tools/check-shard"))
import inventory


class GitFixture(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        home = self.root / "home"
        home.mkdir()
        self.env = {
            key: value for key, value in os.environ.items()
            if not key.startswith(("GIT_", "MAKE"))
            and key not in ("MFLAGS", "WEFT_CHECK_BASE_REF")
        }
        self.env.update(HOME=str(home), GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        self.git("init", "-q")
        if (REPO / SELECTOR).exists():
            self.write(SELECTOR, (REPO / SELECTOR).read_text())

    def git(self, *args):
        return subprocess.check_output(
            ["git", "-C", str(self.root), *args], text=True, env=self.env
        ).strip()

    def write(self, name, body, executable=False):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body)
        if executable:
            path.chmod(0o755)
        return path

    def commit(self):
        self.git("add", ".")
        self.git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                 "commit", "-qm", "Fixture files")

    def baseline(self):
        self.commit()
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.git("checkout", "-q", "--detach")


class SelectorTests(GitFixture):
    def setUp(self):
        super().setUp()
        self.entries = [
            {"name": "fixture-selftest", "kind": "gate", "paths": ["guard"]},
            {"name": "example.test/guard/pkg", "kind": "package", "paths": ["pkg"]},
            {"name": "example.test/test/e2e/slow", "kind": "package", "paths": []},
            {"name": SKIP, "kind": "test", "paths": []},
            {"name": "example.test/lease", "kind": "package", "paths": [], "package_dirs": ["lease"]},
        ]
        self.write(REGISTRY, json.dumps(self.entries))
        self.watched = self.write("guard/input", "original\n")
        self.write("lease/lease.go", "package lease\n")
        self.write("lease/nested/nested.go", "package nested\n")
        self.write("lease/testdata/case.json", "{}\n")
        self.baseline()

    def select(self):
        return subprocess.run([sys.executable, "-B", str(self.root / SELECTOR)],
                              cwd=self.root, env=self.env, capture_output=True, text=True)

    def fields(self):
        result = self.select()
        self.assertEqual(result.returncode, 0, result.stderr)
        return dict(word.split("=", 1) for word in result.stdout.split())

    def test_clean_selection_lists_all_three_omissions(self):
        self.assertEqual(self.fields(), {
            "gates": "fixture-selftest",
            "packages": "example.test/guard/pkg,example.test/test/e2e/slow,example.test/lease",
            "skip": SKIP,
        })

    def lease_omitted(self):
        return "example.test/lease" in self.fields()["packages"].split(",")

    def test_package_file_triggers_package_suite(self):
        self.write("lease/lease.go", "package lease\n\nconst changed = 1\n")
        self.assertFalse(self.lease_omitted(), "a file of the package must admit its suite")

    def test_package_testdata_triggers_package_suite(self):
        self.write("lease/testdata/case.json", "{\"changed\": true}\n")
        self.assertFalse(self.lease_omitted(), "the package's testdata must admit its suite")

    def test_nested_package_leaves_package_suite_omitted(self):
        self.write("lease/nested/nested.go", "package nested\n\nconst changed = 1\n")
        self.assertTrue(self.lease_omitted(), "a nested package is not part of the package")

    def test_invalid_package_dirs_runs_all_suites(self):
        self.entries[4]["package_dirs"] = ["/abs"]
        self.write(REGISTRY, json.dumps(self.entries))
        self.commit()
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.assert_fallback("entry 4 key 'package_dirs'")

    def test_owned_path_triggers_suite(self):
        self.watched.write_text("changed\n")
        fields = self.fields()
        self.assertEqual(fields["gates"], "", "changed guard path must admit its suite")
        self.assertEqual(fields["skip"], SKIP)

    def assert_fallback(self, reason):
        result = self.select()
        self.assertEqual(result.stdout, "")
        self.assertIn("running all suites", result.stderr)
        self.assertIn(reason, result.stderr)

    def test_unresolved_base_runs_all_suites(self):
        self.env["WEFT_CHECK_BASE_REF"] = "missing-fixture-ref"
        self.assert_fallback("missing-fixture-ref")

    def test_unreadable_registry_runs_all_suites(self):
        (self.root / REGISTRY).unlink()
        self.assert_fallback("suites.json")

    def test_invalid_entry_names_index_and_key(self):
        self.entries[1]["paths"] = ["../outside"]
        self.write(REGISTRY, json.dumps(self.entries))
        self.assert_fallback("entry 1 key 'paths'")

    def test_comma_in_name_runs_all_suites(self):
        # Make splits $(call ...) arguments on commas, so no name may carry one.
        self.entries[3]["name"] = "^TestA$|^Test{1,2}$"
        self.write(REGISTRY, json.dumps(self.entries))
        self.commit()
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.assert_fallback("entry 3 key 'name'")

    def test_registry_edit_runs_all_suites(self):
        self.write(REGISTRY, json.dumps(self.entries, indent=2))
        self.assert_fallback("suites.json")


class MakeFixtureTests(GitFixture):
    def test_formatter_selftest_selection(self):
        self.write("Makefile", (REPO / "Makefile").read_text())
        self.write(REGISTRY, (REPO / REGISTRY).read_text())
        for name in ("check-build-toolchain", "go-cache-trim-preflight"):
            self.write(f"internal/scripts/{name}", "#!/bin/sh\nexit 0\n", executable=True)
        live = "lint-gofmt: fixture live check"
        shim = (f'#!/bin/sh\nif [ -z "$LINT_GOFMT_EXTRA_FILES" ]; then echo "{live}"; exit 0; fi\n'
                'printf "%s\\n" "$LINT_GOFMT_EXTRA_FILES"\nexit 1\n')
        self.write("internal/scripts/lint-gofmt", shim, executable=True)
        self.baseline()

        def run(goal):
            result = subprocess.run(
                ["make", "-s", goal, "CHECK_IMPL_GATES=lint-gofmt lint-gofmt-selftest",
                 "VERSION=0.0.0-dev"], cwd=self.root, env=self.env,
                capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(result.stdout.count(live), 1, "the live formatter must run once")
            return result.stdout

        marker = "lint-gofmt-selftest: OK"
        self.assertEqual(run("check-impl").count(marker), 0, "clean default must omit the selftest")
        self.assertEqual(run("check-full-impl").count(marker), 1, "full must run the selftest once")
        self.write("unrelated", "changed\n")
        self.assertEqual(run("check-impl").count(marker), 0, "unrelated edit must leave it omitted")
        self.write("internal/scripts/lint-gofmt", shim + "# changed\n", executable=True)
        self.assertEqual(run("check-impl").count(marker), 1, "guard-path edit must run the selftest once")


class GateGraphTests(GitFixture):
    def setUp(self):
        super().setUp()
        self.write("Makefile", (REPO / "Makefile").read_text())
        registry = (REPO / REGISTRY).read_text()
        self.write(REGISTRY, registry)
        self.entries = json.loads(registry)
        self.baseline()

    def graph(self, goal):
        rules = inventory.database(self.root, self.env, goal)
        return inventory.build_graph(rules, goal)

    def test_clean_default_keeps_live_guards(self):
        full = self.graph("check-full-impl")
        inventory.verify_recipe(full, "test")
        self.assertTrue(FULL_ONLY_GATES <= full.keys())

        optional = {entry["name"] for entry in self.entries if entry["kind"] == "gate"}
        full_goal = full["check-full-impl"]
        full["check-full-impl"] = replace(full_goal, normal=tuple(
            name for name in full_goal.normal if name not in optional | FULL_ONLY_GATES))
        expected = inventory.build_graph(full, "check-full-impl").keys() - {"check-full-impl"}
        default = self.graph("check-impl")
        self.assertSetEqual(default.keys() - {"check-impl"}, expected | LIVE_CHECKS.keys())
        self.assertTrue(LIVE_CHECKS.keys() <= set(default["test"].edges()))

    def test_cli_families_select_budget_gate(self):
        for package in ("enrolltest", "foregroundtest", "recoverytest"):
            with self.subTest(package=package):
                source = self.write(f"internal/cli/{package}/family_test.go", "package fixture\n")
                self.assertIn("check-package-budgets", self.graph("check-impl"))
                source.unlink()

    def test_linter_version_selection_also_reaches_hook_selftest(self):
        self.write("internal/scripts/pre-commit-packages-selftest", "# trigger hook checks\n")
        graph = self.graph("check-impl")
        self.assertIn("verify-golangci-lint-version-selftest", graph)
        self.assertIn("verify-pre-commit-packages-selftest", graph)

    def test_selection_input_change_restores_path_selected_suites(self):
        self.write(REGISTRY, json.dumps(self.entries))
        full = self.graph("check-full-impl")
        default = self.graph("check-impl")
        self.assertSetEqual(default.keys() - {"check-impl"},
                            full.keys() - {"check-full-impl"} - FULL_ONLY_GATES)
        listing = inventory.query(["make", "-s", "check-selection-inventory"],
                                  self.root, self.env)
        omitted = next(line.split(": ", 1)[1].split() for line in listing.splitlines()
                       if line.startswith("  omitted gates: "))
        self.assertSetEqual(set(omitted), FULL_ONLY_GATES)

    def root_test_trace(self, goal):
        # Only expand the test leg. The probe has no route to any unrelated gate.
        probe = ".PHONY: __weft_selection_test\n__weft_selection_test: test\n"
        return inventory.query(["make", "-n", "--no-print-directory", "-f", "Makefile",
                                "-f", "-", "__weft_selection_test", "MAKECMDGOALS=" + goal],
                               self.root, self.env, probe)

    def test_package_fallback_filters_match_each_live_check(self):
        trace = self.root_test_trace("check-impl")
        commands = [shlex.split(line) for line in trace.splitlines()
                    if line.startswith("go run ./tools/cli-test-build-context -- test ")]
        for target, (package, expected) in LIVE_CHECKS.items():
            with self.subTest(target=target):
                matches = [argv for argv in commands if argv[-1] == package]
                self.assertEqual(len(matches), 1, f"expected one live check command for {package}")
                command, = matches
                pattern = command[command.index("-run") + 1]
                # Go returns success even when -run matches nothing. Discover
                # names with the actual recipe's filter without running tests.
                listing = inventory.query(["go", "test", "-list", pattern, package], REPO, os.environ)
                self.assertSetEqual({line for line in listing.splitlines() if line.startswith("Test")},
                                    expected, f"{package}: live filter {pattern!r}")

        for goal in ("check-full-impl", "test"):
            trace = self.root_test_trace(goal)
            for package, _ in LIVE_CHECKS.values():
                with self.subTest(goal=goal, package=package):
                    self.assertNotIn(" " + package + "\n", trace,
                                     "ordinary package discovery supplies the live checks")

    def test_only_excluded_packages_need_fallback_targets(self):
        for target, guard_path in (
            ("check-run-binding-guard", "tools/verify-module-selfcontained/main.go"),
            ("check-makefile-test-guards", "internal/scripts/check-lock"),
        ):
            with self.subTest(guard_path=guard_path):
                edited = self.write(guard_path, "fixture change\n")
                try:
                    graph = self.graph("check-impl")
                    self.assertSetEqual(graph.keys() & LIVE_CHECKS.keys(), LIVE_CHECKS.keys() - {target})
                finally:
                    edited.unlink()

    def test_default_engine_skip_tracks_rehearsal_sources(self):
        def serial_skip(goal):
            _, marker, command = self.root_test_trace(goal).partition("go run ./tools/e2e-test run ")
            self.assertTrue(marker, "the serial test command must be present")
            args = shlex.split(command.splitlines()[0].partition(" ) || ")[0])
            return args[args.index("-skip") + 1] if "-skip" in args else ""

        self.assertIn(ENGINE_MUTATIONS, serial_skip("check-impl"))
        self.assertEqual(serial_skip("check-full-impl"), "")
        self.write("internal/app/engine_resolution_guard_test.go", "// trigger mutation rehearsal\n")
        self.assertNotIn(ENGINE_MUTATIONS, serial_skip("check-impl"))


if __name__ == "__main__":
    unittest.main()
