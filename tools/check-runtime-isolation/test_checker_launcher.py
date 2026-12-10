"""Run the checker with a prepared probe in synthetic-HOME tests."""
import importlib.util
from pathlib import Path
import sys


def load_checker(source):
    spec = importlib.util.spec_from_file_location("checker", source)
    checker = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(checker)
    return checker


def checker_arguments(source, probe):
    return [sys.executable, "-u", "-B", str(Path(__file__).resolve()), str(source), str(probe)]


def main():
    if len(sys.argv) < 4:
        print("usage: test_checker_launcher.py SOURCE PROBE COMMAND [ARG ...]", file=sys.stderr)
        return 2
    source, probe, *command = sys.argv[1:]
    sys.path.insert(0, str(Path(source).parent))
    checker = load_checker(source)
    root = Path.home() / ".weft"
    try:
        return checker.evaluate(command, root, Path(probe))
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"weft_home_isolation_cannot_evaluate path={root} cause={error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
