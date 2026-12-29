"""Validate release inputs and publish only a verified, annotated version tag."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time


VERSION = r'(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)'
ROOT = Path(__file__).resolve().parents[2]


def require(ok, message):
    """Keep safety checks active under optimized Python as well."""
    if not ok:
        raise ValueError(message)


def read(name):
    return (ROOT / name).read_text(encoding='utf-8')


def run(*args, **kwargs):
    return subprocess.check_output(args, cwd=ROOT, text=True, encoding='utf-8', **kwargs).strip()


def history(text, version):
    """Read a single level-two section, respecting dates and exact SemVer boundaries."""
    heads = list(re.finditer(r'^##[ \t]+(.+?)\s*$', text, re.M))
    heading = r'v?' + re.escape(version) + r'(?:\s*(?:[（(]\d{4}-\d\d-\d\d[）)]|[—–-]\s*\d{4}-\d\d-\d\d))?'
    sections = [text[h.end():heads[i + 1].start() if i + 1 < len(heads) else None].strip()
                for i, h in enumerate(heads) if re.fullmatch(heading, h[1].strip())]
    require(len(sections) == 1 and sections[0], 'Expected one nonempty history section for ' + version)
    return sections[0]


def metadata(tag=None):
    """Use the app version or the module history and require both translations."""
    module = re.search(r'^module\s+(\S+)', read('go.mod'), re.M)[1]
    repo = module.removeprefix('github.com/')
    require(re.fullmatch(r'[\w.-]+/[\w.-]+', repo), 'Unexpected module path')
    docs = [read('doc/' + lang + '/version-history.md') for lang in ('zh-cn', 'en-us')]
    app = json.loads(read('mygo.json')) if (ROOT / 'mygo.json').is_file() else None
    if tag:
        require(re.fullmatch('v' + VERSION, tag), 'Expected vX.Y.Z')
        version = tag[1:]
    elif app:
        version = app['version']
    else:
        version = re.search(r'^##\s+v?(' + VERSION + ')', docs[1], re.M)[1]
    require(re.fullmatch(VERSION, version), 'Invalid version')
    if app:
        go = re.search(r'^(?:var|const) Version = "([^"]+)"', read('internal/version/version.go'), re.M)
        require(go and go[1] == app['version'] == version, 'Tag, Go and mygo.json must match')
        require(app['updates']['github'] == repo, 'Unexpected update repository')
        android = app.get('android', {})
        if 'versionCode' in android:
            major, minor, patch = map(int, version.split('.'))
            require(android['versionCode'] == major * 10000 + minor * 100 + patch, 'Android version mismatch')
        config = json.loads(read('.github/distribution.json'))
        if 'cmake' in config:
            require(f"project({config['cmake']} VERSION {version} " in read('backend/CMakeLists.txt'), 'Service version mismatch')
        if 'crate' in config:
            import tomllib
            crate = tomllib.loads(read('core/' + config['crate'] + '/Cargo.toml'))['package']
            locked = tomllib.loads(read('core/Cargo.lock'))['package']
            require(crate['version'] == version and
                    [x['version'] for x in locked if x['name'] == crate['name']] == [version],
                    'Rust workspace version mismatch')
    sections = []
    for lang, doc in zip(('zh-cn', 'en-us'), docs):
        prefix = f'https://github.com/{repo}/blob/v{version}/doc/{lang}/'
        sections.append(re.sub(r'\]\((?![a-z]+:|/|#)([^)]+)\)', lambda m: '](' + prefix + m[1] + ')',
                               history(doc, version)))
    return dict(app=app, repo=repo, module=module, version=version, tag='v' + version,
                name=config.get('display', app['name']) if app else repo.split('/')[1], notes=sections)


def api(repo, path, body=None):
    """Use the workflow token only for the current repository."""
    args = ['gh', 'api', 'repos/' + repo + '/' + path]
    if body is not None:
        args += ['--method', 'PATCH', '--input', '-']
    return json.loads(run(*args, input=json.dumps(body) if body is not None else None, timeout=60))


def certified(repo, sha):
    """Require a full main push. A PR or a documentation-only result cannot satisfy it."""
    path = 'actions/workflows/ci.yml/runs?branch=main&event=push&head_sha=' + sha + '&per_page=50'
    matches = [r for r in api(repo, path)['workflow_runs']
               if r['event'] == 'push' and r['head_branch'] == 'main' and r['head_sha'] == sha
               and r['path'] == '.github/workflows/ci.yml' and r['repository']['full_name'] == repo]
    if not matches:
        return False
    latest = max(matches, key=lambda r: r['id'])
    if latest['status'] != 'completed':
        return False
    require(latest['conclusion'] == 'success', 'The matching main CI did not pass')
    res = api(repo, f"actions/runs/{latest['id']}/jobs?filter=latest&per_page=100")
    jobs = res['jobs']
    require(len(jobs) >= 3 and len(jobs) == res['total_count'] and all(j['head_sha'] == sha and j['conclusion'] == 'success'
                                                   for j in jobs), 'Missing, failed or skipped CI job')
    require(any(j['name'] == 'Changes' for j in jobs), 'Missing change classification')
    require(any(j['name'] == 'Result' and any(s['name'] == 'Full verification' and
                s['conclusion'] == 'success' for s in j['steps']) for j in jobs), 'Full verification missing')
    print('Verified', latest['html_url'])
    return True


def guard(info, wait=False):
    """Recheck Git tag identity and CI before allowing signing or publication."""
    repo, tag = info['repo'], info['tag']
    require(os.getenv('GITHUB_EVENT_NAME') == 'push' and os.getenv('GITHUB_REF') == 'refs/tags/' + tag
            and os.getenv('GITHUB_REPOSITORY') == repo, 'Publication requires a tag push in the module repository')
    sha = run('git', 'rev-parse', 'HEAD')
    require(sha == os.environ['GITHUB_SHA'], 'Unexpected checkout')
    deadline = time.monotonic() + (3600 if wait else 0)
    while not certified(repo, sha):
        require(time.monotonic() < deadline, 'Waiting for a successful main CI timed out')
        time.sleep(30)
    ref = api(repo, 'git/ref/tags/' + tag)['object']
    require(ref['type'] == 'tag', 'Expected an annotated tag')
    obj = api(repo, 'git/tags/' + ref['sha'])
    require(obj['tag'] == tag and obj['object']['type'] == 'commit' and obj['object']['sha'] == sha,
            'Tag does not point to the verified commit')
    run('git', 'merge-base', '--is-ancestor', sha, 'origin/main')


def digest(file):
    with file.open('rb') as stream:
        return 'sha256:' + hashlib.file_digest(stream, 'sha256').hexdigest()


def notes(info, downloads='', notice='', previous=''):
    """Build bilingual notes from the tagged sources and the final distribution names."""
    repo, tag = info['repo'], info['tag']
    root = 'https://github.com/' + repo
    zh, en = info['notes']
    if not info['app']:
        downloads = f"## 使用模块 · Install\n\n```sh\ngo get {info['module']}@{tag}\n```"
    refs = [f'[中文版本历史]({root}/blob/{tag}/doc/zh-cn/version-history.md)',
            f'[English history]({root}/blob/{tag}/doc/en-us/version-history.md)',
            f'[源代码 · Source]({root}/tree/{tag})']
    if previous:
        refs.append(f'[完整变更 · Compare]({root}/compare/{previous}...{tag})')
    return '\n\n'.join(s for s in [notice, '## 本次更新 · What changed', '### 中文', zh,
                                    '### English', en, downloads, ' · '.join(refs)] if s) + '\n'


def versions(repo, tag):
    """Exclude drafts, prereleases and independent tool tags from the stable channel."""
    rows = json.loads(run('gh', 'api', '--paginate', '--slurp',
                          'repos/' + repo + '/releases?per_page=100', timeout=90))
    key = lambda t: tuple(map(int, t[1:].split('.')))
    tags = [r['tag_name'] for page in rows for r in page if not r['draft'] and not r['prerelease']
            and re.fullmatch('v' + VERSION, r['tag_name'])]
    require(tag not in tags, 'Never overwrite a public release')
    return max((t for t in tags if key(t) < key(tag)), key=key, default=''), all(key(t) < key(tag) for t in tags)


def audit(release, tag, title, files):
    """Check the service's stored bytes, including checksums and update metadata."""
    assets = release['assets']
    require(release['tag_name'] == tag and release['name'] == title, 'Unexpected release identity')
    require(len(assets) == len(files) and all(a['state'] == 'uploaded' for a in assets), 'Incomplete upload')
    require({a['name']: (a['size'], a['digest']) for a in assets} == files, 'Asset digest or size mismatch')


def publish(info, folder, body, prerelease):
    """Resume only a matching draft. Refuse to replace public files or move Latest backwards."""
    guard(info)
    repo, tag = info['repo'], info['tag']
    title = info['name'] + ' ' + tag
    previous, promote = versions(repo, tag)
    require(prerelease or promote, 'A newer stable release already exists')
    path = Path(os.environ['RUNNER_TEMP']) / 'release-notes.md'
    marker = '<!-- source-commit ' + os.environ['GITHUB_SHA'] + ' -->\n'
    path.write_text(notes(info, *body, previous=previous) + marker, encoding='utf-8')
    cli = ['gh', 'release']
    drafts = [r for page in json.loads(run('gh', 'api', '--paginate', '--slurp',
              'repos/' + repo + '/releases?per_page=100')) for r in page if r['tag_name'] == tag]
    if drafts:
        require(len(drafts) == 1 and drafts[0]['draft'], 'Public release or conflicting drafts')
        rid = drafts[0]['id']
    else:
        run(*cli, 'create', tag, '-R', repo, '--verify-tag', '--draft', '--title', title,
            '--target', os.environ['GITHUB_SHA'], '--notes-file', str(path))
        rid = json.loads(run(*cli, 'view', tag, '-R', repo, '--json', 'databaseId'))['databaseId']
    endpoint = 'releases/' + str(rid)
    draft = api(repo, endpoint)
    require(draft['draft'] and draft['tag_name'] == tag and draft['name'] == title and
            draft['target_commitish'] in (os.environ['GITHUB_SHA'], 'main') and
            draft['body'].replace('\r\n', '\n').strip() == path.read_text(encoding='utf-8').strip(),
            'Existing draft does not match this commit and release description')
    files = {p.name: (p.stat().st_size, digest(p)) for p in folder.iterdir()}
    existing = {a['name']: (a['size'], a['digest']) for a in draft['assets']}
    require(existing.items() <= files.items(), 'Conflicting draft assets')
    missing = sorted(files.keys() - existing.keys())
    if missing:
        run(*cli, 'upload', tag, '-R', repo, *(str(folder / f) for f in missing))
    staged = api(repo, endpoint)
    require(staged['draft'], 'Draft was changed during upload')
    audit(staged, tag, title, files)
    guard(info)
    require(prerelease or versions(repo, tag)[1], 'Latest changed during publishing')
    api(repo, endpoint, dict(draft=False, prerelease=prerelease, make_latest='false' if prerelease else 'true'))
    final = api(repo, endpoint)
    audit(final, tag, title, files)
    require(not final['draft'] and final['prerelease'] == prerelease, 'Incorrect release channel')
    if not prerelease:
        require(api(repo, 'releases/latest')['id'] == rid, 'Latest audit failed')
    print('Verified', final['html_url'])


def main(command):
    formal = os.getenv('GITHUB_EVENT_NAME') == 'push' and os.getenv('GITHUB_REF_TYPE') == 'tag'
    info = metadata(os.environ['GITHUB_REF_NAME'] if formal else None)
    prerelease = os.getenv('CHANNEL', 'stable') == 'prerelease'
    require(os.getenv('CHANNEL', 'stable') in ('stable', 'prerelease'), 'Invalid release channel')
    if command == 'preflight':
        if formal:
            guard(info, wait=True)
            require(prerelease or versions(info['repo'], info['tag'])[1], 'Non-increasing release')
        print('Verified version and bilingual notes for', info['tag'])
        return
    require(command in ('preview', 'publish'), 'Invalid command')
    require((command == 'publish') == formal, 'Only the tag push may publish')
    folder = Path(os.environ['RUNNER_TEMP']) / 'delivery'
    folder.mkdir()
    body = ()
    if info['app']:
        from packages import assemble
        body = assemble(info, ROOT / 'artifacts', folder, formal, prerelease)
    if formal:
        publish(info, folder, body, prerelease)
    else:
        (folder / 'preview.md').write_text('# ' + info['name'] + ' ' + info['tag'] + '\n\n' +
                                           notes(info, *body), encoding='utf-8')
        print('Preview only. Nothing was published.')


if __name__ == '__main__':
    main(sys.argv[1])
