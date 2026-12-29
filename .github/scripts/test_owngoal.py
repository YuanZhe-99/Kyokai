"""Offline checks for the Linux experiment's release selection."""

import unittest

from owngoal import stable_tag


def release(tag, **fields):
    return dict({'tag_name': tag, 'draft': False, 'prerelease': False, 'published_at': 'published'}, **fields)


class UpstreamTests(unittest.TestCase):
    def test_follows_patches_minors_and_majors(self):
        releases = [release('v1.9.9')]
        for tag in ['v1.9.10', 'v1.10.0', 'v2.0.0']:
            releases.insert(0, release(tag))
            self.assertEqual(stable_tag(reversed(releases)), tag)

    def test_excludes_other_channels_and_unpublished_versions(self):
        excluded = [release('v3.0.0', draft=True), release('v3.0.1', prerelease=True),
                    release('v4.0.0', published_at=None), release('v5.0.0-rc.1'),
                    release('toolchain-xcode-27.3'), release('v1'), release('main')]
        self.assertEqual(stable_tag([*excluded, release('v2.1.0')]), 'v2.1.0')
        with self.assertRaises(RuntimeError):
            stable_tag(excluded)
