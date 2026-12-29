"""Select the newest published owngoal Action release for this Linux job."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
from urllib.request import Request, urlopen


REPO = 'owngoal-dev/xcodebuild-linux-action-arm64'


def stable_tag(releases):
    """Compare numeric versions across majors, excluding toolchain releases and previews."""
    versions = []
    for release in releases:
        if release['draft'] or release['prerelease'] or not release['published_at']:
            continue
        tag = release['tag_name']
        match = re.fullmatch(r'v([0-9]+)\.([0-9]+)\.([0-9]+)', tag)
        if match:
            versions.append((tuple(map(int, match.groups())), tag))
    if not versions:
        raise RuntimeError('No stable owngoal Action release found')
    return max(versions)[1]


def releases():
    """Read every release page from the upstream repository."""
    headers = {'Accept': 'application/vnd.github+json', 'User-Agent': 'mygo-linux-check'}
    token = os.environ.pop('GH_TOKEN', '')
    if token:
        headers['Authorization'] = 'Bearer ' + token
    page = 1
    while True:
        url = f'https://api.github.com/repos/{REPO}/releases?per_page=100&page={page}'
        with urlopen(Request(url, headers=headers), timeout=30) as response:
            batch = json.load(response)
        yield from batch
        if len(batch) < 100:
            return
        page += 1


def prepare():
    """Fetch one release once and share it between verification and the optional guest."""
    tag = stable_tag(releases())
    dest = Path('.github/owngoal')
    dest.mkdir()
    with open(os.environ['GITHUB_OUTPUT'], 'a', encoding='utf-8') as out:
        print('created=true', file=out)
        git = ['git', '-C', str(dest), '-c', 'credential.helper=', '-c', 'fetch.fsckObjects=true']
        subprocess.run([*git, 'init', '-q'], check=True)
        subprocess.run([*git, 'fetch', '-q', '--depth=1', '--no-tags',
                        f'https://github.com/{REPO}.git', f'refs/tags/{tag}'], check=True)
        subprocess.run([*git, 'checkout', '-q', '--detach', 'FETCH_HEAD'], check=True)
        commit = subprocess.check_output([*git, 'rev-parse', 'HEAD'], text=True).strip()
        launcher = dest / 'scripts/run-xcodebuild-linux.sh'
        if launcher.is_file() and not launcher.is_symlink():
            digest = hashlib.sha256(launcher.read_bytes()).hexdigest()
            print(f'launcher_sha256={digest}', file=out)
    message = f'owngoal {tag} ({commit})'
    print(message)
    with open(os.environ['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as summary:
        print(f'[{message}](https://github.com/{REPO}/tree/{commit})', file=summary)


if __name__ == '__main__':
    prepare()
