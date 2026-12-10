"""Opt-in comparison that compiles the untrimmed fixture exporter."""
from unittest.mock import patch

import cache_tests
from test_check import BoundedCase


class FixtureExporterTests(BoundedCase):
    def test_trimpath_preserves_exported_markers(self):
        captured = cache_tests.captured
        commands = []

        def compare_builds(arguments, environment, **kwargs):
            commands.append(arguments)
            untrimmed = [arg for arg in arguments if arg != "-trimpath"]
            trimmed = [*untrimmed[:2], "-trimpath", *untrimmed[2:]]
            results = []
            lines = []
            for command in (trimmed, untrimmed):
                result = captured(command, dict(environment, GOFLAGS=""), **kwargs)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                markers = [line for line in result.stdout.splitlines()
                           if line.startswith("ISOLATION_REFERENCE_JSON=")]
                self.assertEqual(len(markers), 1, result.stdout + result.stderr)
                results.append(result)
                lines.append(markers[0])
            self.assertEqual(lines[0], lines[1])
            print("Trimmed and untrimmed ISOLATION_REFERENCE_JSON lines matched exactly.", flush=True)
            self.assertIn("-trimpath", arguments)
            return results[0]

        with patch.object(cache_tests, "captured", side_effect=compare_builds), \
                patch.object(cache_tests, "load_checker"), patch.object(cache_tests, "publish_fixture"):
            _, markers = cache_tests.build_fixture_repository()
        self.assertEqual(len(commands), 1)
        self.assertEqual(len(markers), 4)
