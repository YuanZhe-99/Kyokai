"""Offline contract tests shared by CI and release preflight."""

import json
from pathlib import Path
import unittest
from unittest.mock import patch

from ci import classify, result, routes, test_summary
import release


class PipelineTests(unittest.TestCase):
    def test_go_summary_distinguishes_testless_packages(self):
        self.assertEqual(test_summary(['{"Action":"pass","Package":"empty"}']), (0, 0, 0))
        events = [dict(Action='pass', Test='TestOne'), dict(Action='pass', Test='TestOne/a'),
                  dict(Action='skip', Test='TestTwo'), dict(Action='output', Output='ok  module (cached)\n')]
        self.assertEqual(test_summary(map(json.dumps, events)), (1, 1, 1))

    def test_version_boundaries(self):
        text = '## 0.3.50\nwrong\n## v0.3.5（2026-12-27）\nright\n## 0.3.4 — 2026-12-26\nold\n'
        self.assertEqual(release.history(text, '0.3.5'), 'right')
        self.assertEqual(release.history(text, '0.3.4'), 'old')
        for bad in ('## 0.3.50\nwrong', text + text, '## v0.3.5\n\n## v0.3.4\nold'):
            with self.assertRaises(ValueError):
                release.history(bad, '0.3.5')

    def test_release_sources(self):
        info = release.metadata()
        self.assertEqual(release.metadata(info['tag']), info)
        for bad in (info['tag'] + '-rc', 'v1.2', 'v00.2.1'):
            with self.assertRaises(ValueError):
                release.metadata(bad)
        if info['app']:
            config = json.loads(release.read('.github/distribution.json'))
            names = [dest.format(v=info['version']) for _, dest, _ in config['downloads']]
            self.assertEqual(len({name.lower() for name in names}), len(names))
            for source, dest, _ in config['downloads']:
                if source != dest:
                    self.assertTrue(source.endswith(('.dmg', '.exe', '.zip')))
                    self.assertFalse(source.endswith('-update.zip'))

    def test_ci_scope(self):
        with patch.dict('os.environ', {'GITHUB_REF_TYPE': 'branch'}):
            self.assertFalse(classify(['doc/en-us/development.md'], 'push')['code'])
            for files in ([], ['.github/workflows/release.yml'], ['doc/zh-cn/version-history.md'],
                          ['scripts/build.sh', 'README.md'], ['unknown']):
                self.assertTrue(all(classify(files, 'push').values()))
            self.assertTrue(all(classify(['README.md'], 'workflow_dispatch').values()))

    def test_unexpected_skip_or_failure_blocks(self):
        needs = {'changes': {'result': 'success', 'outputs': {'code': 'false'}}, 'test': {'result': 'skipped'}}
        result(needs, {'test': 'code'})
        needs['changes']['outputs']['code'] = 'true'
        for state in ('skipped', 'failure', 'cancelled'):
            needs['test']['result'] = state
            with self.assertRaises(ValueError):
                result(needs, {'test': 'code'})

    def test_runner_trust_and_capacity(self):
        env = {'GITHUB_REF': 'refs/heads/main', 'GITHUB_EVENT_NAME': 'pull_request',
               'MYGO_MACOS_ARM64_RUNNER': 'self-hosted', 'MYGO_MACOS_RELEASE_RUNNER': 'self-hosted'}
        mac = 'macos-latest'
        self.assertEqual(routes('ci', env, lambda: self.fail('PR inventory'))[mac], mac)
        env['GITHUB_EVENT_NAME'] = 'push'
        self.assertEqual(routes('ci', env, lambda: [set()])[mac], mac)
        env['MYGO_RUNNER_FALLBACK'] = 'stop'
        with self.assertRaises(ValueError):
            routes('ci', env, lambda: [])
        native = {'self-hosted', 'macos', 'arm64', 'mygo-native'}
        self.assertIn('mygo-native', routes('ci', env, lambda: [native])[mac])
        with self.assertRaises(ValueError):
            routes('ci', env, lambda: [native | {'mygo-release'}])
        env['GITHUB_REF'] = 'refs/tags/v1.2.3'
        with self.assertRaises(ValueError):
            routes('release', env, lambda: [native])

    def test_lab_and_signing_routes_are_distinct(self):
        env = {'GITHUB_REF': 'refs/heads/main', 'GITHUB_EVENT_NAME': 'workflow_dispatch',
               'MYGO_LINUX_ARM64_RUNNER': 'self-hosted', 'MYGO_MACOS_RELEASE_RUNNER': 'self-hosted',
               'MYGO_RUNNER_FALLBACK': 'stop'}
        pool = [{'self-hosted', 'linux', 'arm64', 'mygo-apple-lab'},
                {'self-hosted', 'macos', 'arm64', 'mygo-release'}]
        self.assertIn('mygo-apple-lab', routes('lab', env, lambda: pool)['ubuntu-24.04-arm'])
        self.assertEqual(routes('release', env, lambda: pool)['macos-latest'], 'macos-latest')
        env.update(GITHUB_REF='refs/tags/v1.0.0', GITHUB_EVENT_NAME='push')
        self.assertIn('mygo-release', routes('release', env, lambda: pool)['macos-latest'])
        env['MYGO_MACOS_RELEASE_RUNNER'] = 'unexpected'
        with self.assertRaises(ValueError):
            routes('release', env, lambda: pool)

    def test_public_files_are_immutable_and_latest_is_monotonic(self):
        published = [[dict(tag_name='v1.2.3', draft=False, prerelease=False),
                      dict(tag_name='tools-v2.0.0', draft=False, prerelease=False),
                      dict(tag_name='v1.3.1', draft=False, prerelease=True)]]
        with patch.object(release, 'run', return_value=json.dumps(published)):
            self.assertEqual(release.versions('owner/repo', 'v1.2.4'), ('v1.2.3', True))
            self.assertFalse(release.versions('owner/repo', 'v1.2.2')[1])
            with self.assertRaises(ValueError):
                release.versions('owner/repo', 'v1.2.3')
        entry = dict(name='one', size=7, state='uploaded', digest='sha256:expected')
        draft = dict(name='Example v1.0.0', tag_name='v1.0.0', assets=[entry])
        release.audit(draft, 'v1.0.0', draft['name'], {'one': (7, entry['digest'])})
        with self.assertRaises(ValueError):
            release.audit(draft, 'v1.0.0', draft['name'], {'one': (7, 'sha256:changed')})

    def test_only_full_main_ci_can_publish(self):
        commit = 'a' * 40
        run = {'head_sha': commit, 'head_branch': 'main', 'event': 'push', 'id': 7, 'status': 'completed',
               'repository': {'full_name': 'owner/repo'}, 'conclusion': 'success',
               'html_url': 'ci', 'path': '.github/workflows/ci.yml'}
        job = {'name': 'Result', 'head_sha': commit, 'conclusion': 'success',
               'steps': [{'name': 'Full verification', 'conclusion': 'success'}]}
        matrix = [dict(job, name='Changes'), dict(job, name='Test (ubuntu-latest)'), job]
        responses = [{'workflow_runs': [run]}, {'jobs': matrix, 'total_count': len(matrix)}]
        with patch.object(release, 'api', side_effect=responses):
            self.assertTrue(release.certified('owner/repo', commit))
        job['steps'][0]['conclusion'] = 'skipped'
        with patch.object(release, 'api', side_effect=responses), self.assertRaises(ValueError):
            release.certified('owner/repo', commit)
        run['event'] = 'pull_request'
        with patch.object(release, 'api', side_effect=responses):
            self.assertFalse(release.certified('owner/repo', commit))

    def test_manual_dispatch_cannot_publish(self):
        with patch.dict('os.environ', {'GITHUB_EVENT_NAME': 'workflow_dispatch', 'GITHUB_REF_TYPE': 'tag'}), \
                patch.object(release, 'api') as api, self.assertRaises(ValueError):
            release.main('publish')
        api.assert_not_called()


if __name__ == '__main__':
    unittest.main()
