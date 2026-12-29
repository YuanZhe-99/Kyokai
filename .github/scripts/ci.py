"""Select CI jobs and allowlisted runners. Run on a GitHub-hosted Linux runner."""

from collections import defaultdict, deque
import json
import os
import re
import subprocess
import sys


def output(key, value):
    """Emit one JSON-safe job output, including arrays of cumulative runner labels."""
    with open(os.environ['GITHUB_OUTPUT'], 'a', encoding='utf-8') as out:
        print(key + '=' + json.dumps(value, separators=(',', ':')), file=out)


def changed_paths(base):
    """Treat an unavailable base as a full build and include both sides of renames."""
    if not re.fullmatch('[0-9a-f]{40}', base) or not base.strip('0'):
        return []
    p = subprocess.run(['git', 'diff', '--no-renames', '--name-only', '-z', base, 'HEAD', '--'],
                       capture_output=True)
    return [os.fsdecode(f) for f in p.stdout.split(b'\0') if f] if not p.returncode else []


def classify(paths, event):
    """Only skip native jobs for known docs. Release inputs always get full checks."""
    docs = bool(paths) and all(
        (f == 'README.md' or (f.startswith('doc/') and f.endswith('.md')))
        and not f.endswith('/version-history.md') for f in paths)
    if event == 'workflow_dispatch' or os.getenv('GITHUB_REF_TYPE') == 'tag':
        docs = False
    # Pure Go UI edits in a PR do not change native crate inputs. Go/ABI tests still run.
    ui = bool(paths) and event == 'pull_request' and all(
        f.startswith(('internal/gui/', 'locales/')) and f.endswith(('.go', '.json')) for f in paths)
    return {'code': not docs, 'rust': not (docs or ui), 'android': not docs}


def result(needs, expected):
    """Require every scheduled job, including every matrix aggregate, to succeed."""
    if needs.get('changes', {}).get('result') != 'success' or set(needs) != {'changes', *expected}:
        raise ValueError('Missing classification or incomplete job list')
    flags = needs['changes']['outputs']
    for job, condition in expected.items():
        enabled = 'true' if condition == 'always' else flags.get(condition)
        observed = needs[job]['result']
        print(f'{job} ({condition}={enabled}) {observed}')
        if enabled not in ('true', 'false') or observed != ('success' if enabled == 'true' else 'skipped'):
            raise ValueError('Unexpected job outcome for ' + job)


def test_summary(events):
    """Count top-level cases and keep a bounded context for failed suites."""
    passed = skipped = cached = 0
    logs = defaultdict(lambda: deque(maxlen=80))
    for raw in events:
        try:
            event = json.loads(raw)
        except ValueError:
            print(raw, end='', flush=True)
            continue
        action = event['Action']
        name = event.get('Test', '')
        if name and '/' not in name:
            passed += action == 'pass'
            skipped += action == 'skip'
        text = event.get('Output', '')
        if not name and text.rstrip().endswith('(cached)'):
            cached += 1
        package = event.get('Package', '')
        if text and not text.lstrip().startswith(('=== ', '--- PASS:', '--- SKIP:')):
            if name or action == 'build-output':
                logs[package].append(text)
            else:
                print(text, end='', flush=True)
        if action in ('fail', 'build-fail'):
            print(''.join(logs.pop(package, ())), end='', flush=True)
        if action in ('pass', 'skip') and not name:
            logs.pop(package, None)
    for lines in logs.values():
        print(''.join(lines), end='', flush=True)
    return passed, skipped, cached


def go_test(args):
    """Preserve Go's exit status and fail empty suites even if go test returned zero."""
    with subprocess.Popen(['go', 'test', '-json', *args], text=True, encoding='utf-8',
                          errors='replace', stdout=subprocess.PIPE) as proc:
        passed, skipped, cached = test_summary(proc.stdout)
    line = f'Go tests · {passed} passed · {skipped} skipped · {cached} cached packages'
    print(line)
    if 'GITHUB_STEP_SUMMARY' in os.environ:
        with open(os.environ['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as out:
            print('- ' + line, file=out)
    if proc.returncode or not passed:
        raise SystemExit(proc.returncode or 'No tests passed')


def available():
    """Check capacity only when self-hosting is requested. Never forward credentials."""
    if not os.getenv('GH_TOKEN'):
        return []
    try:
        raw = subprocess.check_output([
            'gh', 'api', '--paginate', '--slurp',
            'repos/' + os.environ['GITHUB_REPOSITORY'] + '/actions/runners?per_page=100',
        ], stderr=subprocess.DEVNULL, timeout=15)
        return [{x['name'].lower() for x in runner['labels']}
                for page in json.loads(raw) for runner in page['runners']
                if runner['status'] == 'online' and not runner['busy']]
    except (subprocess.SubprocessError, OSError, KeyError, ValueError):
        print('::warning::Runner capacity is unavailable')
        return []


def routes(kind, env, inventory=available):
    """Map a trusted event to fixed routes. An experiment never selects a signer."""
    hosts = {
        'macos-latest': ('MACOS_ARM64', 'macOS', 'ARM64', 'mygo-native'),
        'macos-15-intel': ('MACOS_X64', 'macOS', 'X64', 'mygo-native'),
        'ubuntu-24.04-arm': ('LINUX_ARM64', 'linux', 'ARM64', 'mygo-native'),
    }
    if kind == 'lab':
        hosts = {'ubuntu-24.04-arm': ('LINUX_ARM64', 'linux', 'ARM64', 'mygo-apple-lab')}
    if kind == 'release':
        hosts = {'macos-latest': ('MACOS_RELEASE', 'macOS', 'ARM64', 'mygo-release')}
    ref, event = env.get('GITHUB_REF', ''), env.get('GITHUB_EVENT_NAME', '')
    trusted = ref == 'refs/heads/main' and event in ('push', 'workflow_dispatch', 'schedule')
    if kind == 'release':
        trusted = (event == 'push' and ref.startswith('refs/tags/v')) or (
            ref == 'refs/heads/main' and env.get('MAINTENANCE') == 'true' and trusted)
    fallback = env.get('MYGO_RUNNER_FALLBACK') or 'github'
    if fallback not in ('github', 'stop'):
        raise ValueError('Invalid MYGO_RUNNER_FALLBACK')
    selected, pool = {}, None
    for hosted, (role, system, arch, label) in hosts.items():
        selected[hosted] = hosted
        if not trusted:
            continue
        mode = env.get('MYGO_' + role + '_RUNNER') or 'github'
        if mode == 'github':
            continue
        if mode != 'self-hosted':
            raise ValueError('Invalid runner choice for ' + role)
        labels = ['self-hosted', system, arch, label]
        if pool is None:
            pool = inventory()
        # A machine labelled for both signing and testing is not isolated.
        roles = {'mygo-release', 'mygo-native', 'mygo-apple-lab'}
        if any(set(map(str.lower, labels)) <= item and item & roles == {label} for item in pool):
            selected[hosted] = labels
        elif fallback == 'stop':
            raise ValueError('No eligible idle runner for ' + role)
        else:
            print('::warning::Using hosted ' + hosted + ' for ' + role)
    return selected


if __name__ == '__main__':
    command = sys.argv[1]
    if command == 'changes':
        flags = classify(changed_paths(os.getenv('BASE', '')), os.environ['GITHUB_EVENT_NAME'])
        for name, value in flags.items():
            output(name, value)
        print(json.dumps(flags))
        if not flags['code']:
            print('Only documentation changed. Platform builds are omitted.')
    elif command == 'result':
        result(json.loads(os.environ['NEEDS']), json.loads(os.environ['EXPECTED']))
    elif command == 'test':
        go_test(sys.argv[2:])
    elif command in ('ci', 'release', 'lab'):
        output('runners', routes(command, os.environ))
    else:
        raise SystemExit('Unknown CI command')
