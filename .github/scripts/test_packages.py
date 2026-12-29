"""Rehearse release assembly using isolated keys, tiny files and no remote API."""

import base64
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from zipfile import ZipFile

import packages
import release


class ReleaseFiles(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.temp = Path(tmp.name)
        self.input = self.temp / 'artifacts'
        self.info = release.metadata()
        self.cfg = json.loads(release.read('.github/distribution.json'))
        self.version = self.info['version']
        self.files = self.input / self.cfg['artifacts'][0]
        for name in self.cfg['artifacts']:
            directory = self.input / name
            directory.mkdir(parents=True)
            if 'updates' in self.cfg:
                notices = directory / name.replace('package-', 'licenses-')
                notices.mkdir()
                (notices / 'SOURCE.txt').write_bytes(b'fixture')
        for name, _, _ in self.cfg['downloads']:
            file = self.files / name.format(v=self.version)
            if file.suffix == '.zip' and 'companion' in self.cfg:
                with ZipFile(file, 'w') as z:
                    z.writestr('windows/companion/' + self.cfg['companion'].format(v=self.version), b'fixture')
            else:
                file.write_bytes(b'fixture')
        if any(t.startswith('darwin') for t in self.cfg['targets']):
            (self.files / 'mac-signing.txt').write_text('adhoc')

    def openssl(self, *args):
        return subprocess.check_output(['openssl', *args], cwd=self.temp)

    def sign(self, data):
        (self.temp / 'message').write_bytes(data)
        sig = self.openssl('pkeyutl', '-sign', '-inkey', 'test.pem', '-rawin', '-in', 'message')
        return base64.b64encode(sig).decode()

    def signed_files(self):
        """Produce target-specific synthetic update feeds without any repository keys."""
        self.openssl('genpkey', '-algorithm', 'ED25519', '-out', 'test.pem')
        key = self.openssl('pkey', '-in', 'test.pem', '-pubout', '-outform', 'DER')[-32:]
        app = self.info['app']
        app['updates']['publicKey'] = base64.b64encode(key).decode()
        for target in self.cfg['targets']:
            if 'updates' in self.cfg:
                name = self.cfg['updates'][target].format(v=self.version)
                osname, arch = target.split('-')
                with ZipFile(self.files / name, 'w') as z:
                    meta = dict(product=self.cfg['product'], version=self.version, os=osname,
                                arch='x64' if arch == 'amd64' else 'ARM64')
                    z.writestr('update.json', json.dumps(meta))
                    z.writestr('setup.exe' if osname == 'windows' else self.cfg['bundle'] + '/Contents/Info.plist',
                               b'fixture')
                data = (self.files / name).read_bytes()
                manifest = dict(url=name, size=len(data), signature=self.sign(hashlib.sha256(data).digest()))
            else:
                def entry(kind, old):
                    version = self.version
                    suffix = f'{old}-to-{version}-{target}.delta' if old else f'{version}-{target}.tar.gz'
                    name = self.cfg['slug'] + '-' + suffix
                    data = (kind + target).encode()
                    (self.files / name).write_bytes(data)
                    sha = hashlib.sha256(data).digest()
                    statement = (f"mygo-update-file-2\napp {app['identifier']}\nkind {kind}\ntarget {target}\n"
                                 f'version {version}\nfrom {old}\nsha256 {sha.hex()}\n')
                    url = f"https://github.com/{self.info['repo']}/releases/download/v{version}/{name}"
                    return dict(url=url, size=len(data), signature=self.sign(sha),
                                signature2=self.sign(statement.encode()))

                manifest = entry('archive', '')
                manifest['deltas'] = [dict(entry('delta', '0.0.0'), **{'from': '0.0.0'})]
            manifest['version'] = self.version
            (self.files / ('update-' + target + '.json')).write_text(json.dumps(manifest))

    def stage(self, name, formal=True, prerelease=False):
        dest = self.temp / name
        dest.mkdir()
        packages.assemble(self.info, self.input, dest, formal, prerelease)
        return dest

    def test_preview_and_partial_release(self):
        self.stage('preview', False)
        if 'updates' in self.cfg:
            self.stage('explicit-preview-channel', prerelease=True)
        with self.assertRaises(ValueError):
            self.stage('missing-updates')
        (self.files / 'update-windows-amd64.json').write_text('{}')
        with self.assertRaises(ValueError):
            self.stage('partial')

    def test_duplicate_and_missing_package(self):
        name = self.cfg['downloads'][0][0].format(v=self.version)
        duplicate = self.input / self.cfg['artifacts'][1] / name
        duplicate.write_bytes(b'duplicate')
        with self.assertRaises(ValueError):
            self.stage('duplicate', False)
        duplicate.unlink()
        (self.files / name).unlink()
        with self.assertRaises(ValueError):
            self.stage('missing', False)

    def test_signed_release_and_tampering(self):
        self.signed_files()
        folder = self.stage('signed')
        sums, = folder.glob('SHA256SUMS*')
        actual = {q.name: release.digest(q).split(':')[1] for q in folder.iterdir() if q != sums}
        self.assertEqual(actual, {line[66:]: line[:64] for line in sums.read_text().splitlines()})
        feed = folder / 'update-windows-amd64.json'
        doc = json.loads(feed.read_bytes())
        payload = folder / doc['url'].split('/')[-1]
        data = payload.read_bytes()
        payload.write_bytes(bytes([data[0] ^ 1]) + data[1:])
        with self.assertRaises(subprocess.CalledProcessError):
            packages.verify_updates(self.info, folder, self.cfg, True)
        payload.write_bytes(data)
        doc['url'] = 'https://example.invalid/file'
        feed.write_text(json.dumps(doc))
        with self.assertRaises(ValueError):
            packages.verify_updates(self.info, folder, self.cfg, True)


if __name__ == '__main__':
    unittest.main()
