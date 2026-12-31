import hashlib
import importlib.util
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'installer'))
import maintenance  # noqa: E402
spec = importlib.util.spec_from_file_location('build_installer', ROOT / 'release/build-installer.py')
build = importlib.util.module_from_spec(spec); spec.loader.exec_module(build)

# installer/pins.json of every release up to alpha.105. Their maintenance helper compares
# runtime_pins_sha256 with this and hides every release that says anything else.
ALPHA_105 = 'f029fe30584e18cc482d3ad25a2280dd0511321e8706944589054e7eac8179a5'
K3S_ALPHA_105 = {'amd64': '12f81c9bb5b71e098a4f7a2d187e350902a9339a6c3d5e56c20a03f7a417e07f',
                 'arm64': '898476e008704289382377ef19946f23b511cf2678042cb5c8aef991e64f840a'}


class RuntimeCompatibilityTests(unittest.TestCase):
    def manifest(self):
        return dict(schema_version=1, version='0.1.0-alpha.106', from_versions=['0.1.0-alpha.105'], **build.runtime_compatibility())

    def test_alpha_105_helpers_still_accept_a_new_release(self):
        self.assertEqual(self.manifest()['runtime_pins_sha256'], ALPHA_105)

    def test_new_kit_accepts_old_and_new_installations(self):
        pins = json.loads((ROOT / 'installer/pins.json').read_text())
        for digest in (ALPHA_105, hashlib.sha256((ROOT / 'installer/pins.json').read_bytes()).hexdigest()):
            with patch.object(maintenance.host, 'digest', return_value=digest):
                maintenance.validate_manifest(self.manifest(), '0.1.0-alpha.105', '0.1.0-alpha.106')
        for arch, digest in K3S_ALPHA_105.items():
            with patch.object(maintenance.host, 'digest', return_value=digest):
                self.assertTrue(maintenance.accepted_k3s(pins, arch, ROOT / 'LICENSE'))
        self.assertTrue(any('17.11-alpine@sha256:18cfe3ef' in image for image in pins['postgres_also_accepted']))

    def test_changed_pins_must_be_declared(self):
        with patch.object(build.host, 'digest', return_value='0' * 64), self.assertRaisesRegex(ValueError, 'runtime-compatibility.json'):
            build.runtime_compatibility()

    def test_pins_are_complete_for_both_architectures(self):
        pins = json.loads((ROOT / 'installer/pins.json').read_text())
        for name in ('k3s', 'helm', 'node'):
            for arch in ('amd64', 'arm64'):
                pin = pins[name][arch]
                self.assertRegex(pin['sha256'], r'^[0-9a-f]{64}$')
                self.assertIn(pins[name]['version'].replace('+', '%2B'), pin['url'])


if __name__ == '__main__': unittest.main()
