#!/usr/bin/env python3
"""Manual D2 base/fixed measurement collector; never invoked by make check.

Run the prescribed isolation-wrapper go-test command after --. Preserve its rc,
JSON stream, stderr and an explicit per-item failure record after a crash.
"""
import argparse
import json
import os
import re
from pathlib import Path
import signal
import subprocess
import sys

ITEMS = {
    '01': ('workflow_gate_verdict_rows', 'Workflow verdict recording predates D2.'),
    '02': ('transition_structured_code_not_worker_path', 'Real docs error already preserves its code; wrapper proof is separate.'),
    '03': ('docs_current_attested_sandbox', 'Base lacks live ephemeral-root admission; current lease is refused by the old allowlist.'),
    '04': ('worker_incapable_bindings_admission', 'Base lacks worker-context admission validation.'),
    '05': ('local_delivery_and_external_effect', 'Own-commit push requires the new typed external-effect outcome.'),
    '06': ('process_success_terminal', 'Base completion does not resolve the custom success terminal.'),
    '07': ('invalid_prompt_executor_admission', 'Base may create prompt work before executor validation.'),
    '08': ('guarded_pi_hermetic_classification_tool', 'Repository tool is absent at base and independent of host override.'),
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output-dir', required=True)
    parser.add_argument('--base', action='store_true')
    parser.add_argument('--items', help='Comma-separated item numbers for a focused evidence update')
    parser.add_argument('--input', help='Replay an existing raw measurement log instead of launching a command')
    parser.add_argument('--recorded-exit-code', type=int, default=0)
    parser.add_argument('command', nargs=argparse.REMAINDER)
    args = parser.parse_args()
    command = args.command
    if command[:1] == ['--']:
        command = command[1:]
    if not command and not args.input:
        parser.error('an isolation-wrapper command is required after --')
    dest = Path(args.output_dir)
    dest.mkdir(parents=True, exist_ok=True)
    failure = None
    stdout, stderr, rc = '', '', 2
    if args.input:
        try:
            stdout = Path(args.input).read_text()
            rc = args.recorded_exit_code
        except OSError as error:
            failure = f'Cannot read recorded measurement: {error}'
    else:
        try:
            with subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                  text=True, start_new_session=True) as process:
                try:
                    stdout, stderr = process.communicate(timeout=900)
                except subprocess.TimeoutExpired:
                    failure = 'Measurement exceeded 900s; sent TERM to its owned process group.'
                    os.killpg(process.pid, signal.SIGTERM)
                    try:
                        stdout, stderr = process.communicate(timeout=30)
                    except subprocess.TimeoutExpired:
                        os.killpg(process.pid, signal.SIGKILL)
                        stdout, stderr = process.communicate()
                rc = process.returncode
        except OSError as error:
            failure = f'Could not launch measurement command: {type(error).__name__}: {error}'
    if rc < 0:
        failure = f'Measurement process terminated by signal {-rc}.'
    events = []
    for line in stdout.splitlines():
        try:
            event = json.loads(line)
            if isinstance(event, dict) and 'Action' in event:
                events.append(event)
        except json.JSONDecodeError:
            pass  # check.py adds its own readable isolation verdict after Go JSON.
    # The coordinator may require the literal non-JSON go-test invocation.
    # Failure output still carries named subtest boundaries and their evidence.
    if not events:
        current = None
        for line in stdout.splitlines(keepends=True):
            match = re.search(r'--- (FAIL|PASS|SKIP): (TestD2Capstone(?:/[^\s]+)?)', line)
            if match:
                current = match.group(2)
                events.append({'Action': match.group(1).lower(), 'Test': current})
            if current:
                events.append({'Action': 'output', 'Test': current, 'Output': line})
            if re.match(r'FAIL\s+wefthq.dev/weft/test/e2e/capstones/workerpathcorrectness', line):
                events.append({'Action': 'fail'})
    crash_output = next((event.get('Output', '').strip() for event in events
                         if any(token in event.get('Output', '') for token in ('panic:', 'fatal error:', 'signal: killed', 'signal: segmentation fault'))), None)
    crash = crash_output is not None
    if crash:
        failure = 'Go test subprocess crashed: ' + crash_output[:500] + '; full output/stderr preserved.'
    if not any(e['Action'] in ('pass', 'fail') and not e.get('Test') for e in events):
        failure = failure or f'Measurement exited rc={rc} without a Go package terminal; stderr tail: {stderr[-500:]!r}'
    records = []
    requested = set(args.items.split(',')) if args.items else set(ITEMS)
    for item, (name, reason) in ITEMS.items():
        if item not in requested:
            continue
        test = f'TestD2Capstone/{item}_{name}'
        selected = [e for e in events if e.get('Test') == test]
        terminal = [e for e in selected if e['Action'] in ('pass', 'fail', 'skip')]
        status = terminal[-1]['Action'] if terminal else 'missing_terminal'
        complete = bool(terminal) and not (crash and status == 'fail')
        classification = None
        if complete:
            classification = ('not applicable' if item == '08' and args.base else
                              'red at base' if args.base and status == 'fail' else
                              'non-discriminating' if args.base else status)
        detail = reason if complete else (failure or f'No complete Go terminal for {test}; process rc={rc}.')
        records.append({'item': int(item), 'test': test, 'raw_status': status,
                        'classification': classification, 'reason': detail,
                        'measurement_complete': complete,
                        'carrier': 'repository tool' if item == '08' else 'bundled stdio' if item == '02' else 'admission' if item in ('04', '07') else 'worker',
                        'boundary_output': ''.join(e.get('Output', '') for e in events if e.get('Test', '') == test or e.get('Test', '').startswith(test + '/')),
                        'arms': [{'test': e['Test'], 'status': e['Action']} for e in events
                                 if e.get('Test', '').startswith(test + '/') and e['Action'] in ('pass', 'fail', 'skip')]})
    collector_rc = rc if rc else (0 if all(r['measurement_complete'] for r in records) else 2)
    result = {'collector_exit_code': collector_rc, 'command': command, 'replayed_from': args.input, 'host_override': os.environ.get('WEFT_CAPSTONE_BINARY'), 'exit_code': rc, 'process_failure': failure,
              'items': records}
    (dest / 'go-test.jsonl').write_text(stdout)
    (dest / 'stderr.txt').write_text(stderr)
    (dest / 'exit-code.txt').write_text(str(rc) + '\n')
    (dest / 'item-results.json').write_text(json.dumps(result, indent=2) + '\n')
    lines = ['| Item | Raw status | Classification | Reason |', '|---|---|---|---|']
    lines.extend(f"| {r['item']} | {r['raw_status']} | {r['classification'] or 'incomplete measurement'} | {r['reason']} |" for r in records)
    (dest / 'results.md').write_text('\n'.join(lines) + '\n')
    print('\n'.join(lines))
    return collector_rc if collector_rc >= 0 else 128 - collector_rc


if __name__ == '__main__':
    sys.exit(main())
