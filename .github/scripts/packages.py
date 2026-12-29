"""Stage manual downloads separately from the versioned updater protocol."""

import base64
import hashlib
import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
from urllib.parse import quote
from zipfile import ZipFile, ZIP_DEFLATED

from release import VERSION, digest, read, require


def verify_signature(public, signature, message):
    """Verify the existing Ed25519 formats using the Ubuntu runner's OpenSSL 3."""
    key = base64.b64decode(public, validate=True)
    sig = base64.b64decode(signature, validate=True)
    require(len(key) == 32 and len(sig) == 64, 'Invalid update key or signature size')
    with tempfile.TemporaryDirectory() as temp:
        work = Path(temp)
        # RFC 8410 SubjectPublicKeyInfo for an Ed25519 public key.
        (work / 'key.der').write_bytes(bytes.fromhex('302a300506032b6570032100') + key)
        (work / 'signature').write_bytes(sig)
        (work / 'message').write_bytes(message)
        subprocess.run(['openssl', 'pkeyutl', '-verify', '-pubin', '-keyform', 'DER', '-inkey', 'key.der',
                        '-rawin', '-in', 'message', '-sigfile', 'signature'], cwd=work, check=True,
                       stdout=subprocess.DEVNULL)


def verify_updates(info, folder, config, signed):
    """Reject partial platforms, stale URLs, unsigned data and unreferenced deltas."""
    version, app = info['version'], info['app']
    expected = set(config['targets']) if signed else set()
    feeds = {p.name[7:-5]: p for p in folder.glob('update-*.json')}
    require(set(feeds) == expected, 'Update manifests do not match release channel and target list')
    referenced = set()
    for target, path in feeds.items():
        require(path.stat().st_size <= 2_000_000, 'Oversized manifest')
        doc = json.loads(path.read_bytes())
        require(doc['version'] == version, 'Unexpected manifest version')
        sources = set()
        for kind, row in [('archive', doc)] + [('delta', x) for x in doc.get('deltas', [])]:
            old = ''
            if kind == 'delta':
                old = row['from']
                require(re.fullmatch(VERSION, old) and old not in sources, 'Invalid delta history')
                require(tuple(map(int, old.split('.'))) < tuple(map(int, version.split('.'))), 'Future delta base')
                sources.add(old)
            if 'updates' in config:
                require(kind == 'archive', 'Unexpected incremental ZIP')
                name = config['updates'][target].format(v=version)
                url = name
            else:
                suffix = f'{old}-to-{version}-{target}.delta' if old else f'{version}-{target}.tar.gz'
                name = config['slug'] + '-' + suffix
                url = f"https://github.com/{info['repo']}/releases/download/{info['tag']}/{name}"
            require(row['url'] == url and name not in referenced, 'Unexpected update URL for ' + target)
            file = folder / name
            require(file.is_file() and file.stat().st_size == row['size'] > 0, 'Bad file or size for ' + name)
            sha = digest(file).split(':')[1]
            public = app['updates']['publicKey']
            verify_signature(public, row['signature'], bytes.fromhex(sha))
            if 'updates' not in config:
                message = (f"mygo-update-file-2\napp {app['identifier']}\nkind {kind}\ntarget {target}\n"
                           f'version {version}\nfrom {old}\nsha256 {sha}\n')
                verify_signature(public, row['signature2'], message.encode())
            else:
                check_zip(file, version, target, config, folder)
            referenced.add(name)
    for file in folder.iterdir():
        if file.name.endswith(('.delta', '-update.zip', '.tar.gz')):
            if not signed and file.name in {f"{config['slug']}-{version}-linux-{a}.tar.gz" for a in ('amd64', 'arm64')}:
                continue
            require(file.name in referenced, 'Unreferenced update file ' + file.name)


def check_zip(file, version, target, config, directory):
    """Check package identity and match the embedded setup to the manual download."""
    system, arch = target.split('-')
    with ZipFile(file) as archive:
        meta = json.loads(archive.read('update.json'))
        require(meta['product'] == config['product'] and meta['version'] == version and
                (meta.get('os') or 'windows') == system and
                meta['arch'] == ('x64' if arch == 'amd64' else 'ARM64'), 'ZIP identity mismatch')
        if system == 'windows':
            setup = directory / f"{config['slug']}-{version}-{target}-setup.exe"
            with archive.open('setup.exe') as source:
                require(digest(setup) == 'sha256:' + hashlib.file_digest(source, 'sha256').hexdigest(),
                        'Windows installer does not match signed update')
        else:
            require(config['bundle'] + '/Contents/Info.plist' in archive.namelist(), 'Missing application bundle')


def stage(info, config, artifacts, folder):
    """Allow only declared platform directories and manual file mappings."""
    version = info['version']
    mapping = {src.format(v=version): (dest.format(v=version), label)
               for src, dest, label in config['downloads']}
    require(len(mapping) == len(config['downloads']), 'Duplicate download source')
    roots = {artifacts / name for name in config['artifacts']}
    require(all(d.is_dir() for d in roots), 'Missing packaging job')
    if 'updates' in config:
        with ZipFile(folder / (config['product'] + '-' + version + '-licenses.zip'), 'x', ZIP_DEFLATED) as bundle:
            for root in sorted(roots):
                platform = root.name.removeprefix('package-')
                notices = root / ('licenses-' + platform)
                require((notices / 'SOURCE.txt').is_file(), 'Missing source notice for ' + platform)
                for p in sorted(notices.rglob('*')):
                    if p.is_file():
                        bundle.write(p, platform + '/' + p.relative_to(notices).as_posix())
    seen = {p.name.casefold() for p in folder.iterdir()}
    signing = None
    for root in sorted(roots):
        for file in sorted(root.rglob('*')):
            require(not file.is_symlink(), 'Unexpected symlink')
            if file.is_dir():
                continue
            if 'updates' in config and file.relative_to(root).parts[0].startswith('licenses-'):
                continue
            require(file.stat().st_size > 0, 'Empty artifact ' + file.name)
            if file.name == 'mac-signing.txt':
                require(signing is None, 'Duplicate macOS signing report')
                signing = file.read_text().strip()
                continue
            original = file.name
            name = mapping.get(original, (original, ''))[0]
            if original not in mapping:
                require(original.endswith(('.delta', '.tar.gz', '-update.zip')) or
                        (original.startswith('update-') and original.endswith('.json')),
                        'Unrecognized download ' + original)
            require(re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._+-]*', name) and name.casefold() not in seen,
                    'Unsafe or duplicate file ' + name)
            seen.add(name.casefold())
            shutil.copyfile(file, folder / name)
    for name, _ in mapping.values():
        require((folder / name).is_file(), 'Missing required download ' + name)
    if any(t.startswith('darwin-') for t in config['targets']):
        require(signing in ('adhoc', 'certificate'), 'Missing macOS signing report')
    if config.get('companion'):
        apk = folder / config['companion'].format(v=version)
        for name, _ in mapping.values():
            if name.endswith('-portable.zip'):
                with ZipFile(folder / name) as z:
                    paths = [p for p in z.namelist() if p.endswith('/companion/' + apk.name)]
                    require(len(paths) == 1, 'Missing bundled companion')
                    with z.open(paths[0]) as embedded:
                        require('sha256:' + hashlib.file_digest(embedded, 'sha256').hexdigest() == digest(apk),
                                'Companion APK differs from standalone download')
    return list(mapping.values()), signing


def assemble(info, artifacts, folder, formal, prerelease):
    """Keep all updater filenames stable and use actual upload names for links and sums."""
    config = json.loads(read('.github/distribution.json'))
    require(not prerelease or 'updates' in config, 'Unsupported channel')
    downloads, signing = stage(info, config, artifacts, folder)
    signed = formal and not prerelease
    verify_updates(info, folder, config, signed)
    if 'updates' in config and signed:
        # The app signs the ZIP, not the release note. Keep all signed bytes intact.
        summary = '\n\n'.join(text.split('\n\n')[0][:800] for text in info['notes'])
        for path in folder.glob('update-*.json'):
            manifest = json.loads(path.read_bytes())
            manifest['notes'] = summary
            path.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        verify_updates(info, folder, config, signed)
    checksums = ''.join(f"{digest(p).split(':')[1]}  {p.name}\n" for p in sorted(folder.iterdir()))
    checksum = 'SHA256SUMS' if 'updates' in config else 'SHA256SUMS.txt'
    (folder / checksum).write_text(checksums, encoding='utf-8', newline='\n')
    root = f"https://github.com/{info['repo']}/releases/download/{info['tag']}/"
    table = ['## 下载 · Downloads', '', '| 平台 · Platform | 文件 · File | MiB |', '|---|---|---:|']
    for name, label in downloads:
        size = (folder / name).stat().st_size / 1048576
        link = f'[{name}]({root}{quote(name)})' if formal else f'`{name}`'
        table.append(f'| {label} | {link} | {size:.1f} |')
    table += ['', '## 升级与校验 · Updates and verification', '']
    if signed:
        table.append('应用内更新使用签名更新包。手动安装请选择上表中的文件。 '
                     'In-app updates use signed archives. For manual installation, use the table above.')
    else:
        table.append('此构建不提供签名更新。 Signed updates are unavailable in this build.')
    table += ['', 'Windows 安装器未经 Authenticode 签名。 Windows installers are not Authenticode-signed.']
    if signing:
        identity = '证书签名 · certificate' if signing == 'certificate' else '临时签名 · ad hoc'
        table += ['', f'macOS · {identity} · 未经 Apple 公证 · Not notarized by Apple.']
    notice = '' if formal else '**仅供演练 · Preview only**'
    if 'updates' in config:
        notice += '\n\n**测试构建 · Test build**'
        license_name = config['product'] + '-' + info['version'] + '-licenses.zip'
        table += ['', '自动更新默认关闭。macOS 14.4+ 仅支持 Apple Silicon 和完整文件同步。 '
                  'Automatic updates are off by default. macOS 14.4+ requires Apple Silicon and syncs full files.',
                  '', 'GPL-3.0 · 许可证与源码说明 · Licenses and corresponding sources (`SOURCE.txt`) · '
                  + (f'[{license_name}]({root}{license_name})' if formal else license_name)]
    table += ['', f'[SHA-256]({root}{checksum})' if formal else checksum]
    return '\n'.join(table), notice.strip()
