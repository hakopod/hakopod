"""Release publication requires native host evidence for the exact shipped bytes."""
import copy
import hashlib
import json
from pathlib import Path
import runpy
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

MODULE = runpy.run_path(str(Path(__file__).with_name('host-acceptance.py')))


class HostEvidenceTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        for name in ('release.tar.gz', 'installer.sh'):
            (self.directory / name).write_bytes(b'actual release bytes')
        hashes = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in self.directory.iterdir()}
        self.reports = [dict(status='passed', version='0.1.0', source_revision='commit',
                             artifact_sha256=hashes, machine=machine, mode=mode)
                        for machine, mode in [('x86_64', 'managed'), ('aarch64', 'managed'),
                                              ('x86_64', 'local'), ('x86_64', 'external')]]

    def verify(self, reports=None):
        MODULE['verify_reports'](self.directory, reports or self.reports, '0.1.0', 'commit')

    def test_all_modes_and_native_architectures_pass(self):
        self.verify()

    def test_declared_upgrade_requires_all_native_source_cases(self):
        (self.directory / 'upgrade.json').write_text(json.dumps({'from_versions': ['0.0.9']}))
        with self.assertRaisesRegex(ValueError, 'incomplete'): self.verify()
        upgrades = copy.deepcopy(self.reports)
        for report in upgrades:
            report.update(upgrade_from='0.0.9', upgrade_method='bootstrap', source_artifact_sha256={'source.tar.gz': 'a'*64})
        self.verify(self.reports + upgrades)
        for index in range(4):
            with self.assertRaisesRegex(ValueError, 'incomplete'):
                self.verify(self.reports + upgrades[:index] + upgrades[index+1:])

    def test_upgrade_requires_published_source_evidence(self):
        (self.directory / 'upgrade.json').write_text(json.dumps({'from_versions': ['0.0.9']}))
        upgrades = [dict(report, upgrade_from='0.0.9') for report in self.reports]
        with self.assertRaisesRegex(ValueError, 'published source'): self.verify(self.reports + upgrades)

    def test_modified_shipped_bytes_fail(self):
        (self.directory / 'release.tar.gz').write_bytes(b'changed after testing')
        with self.assertRaises(ValueError):
            self.verify()

    def test_missing_arm_or_database_mode_fails(self):
        for index in range(4):
            with self.subTest(index=index), self.assertRaises(ValueError):
                self.verify(self.reports[:index] + self.reports[index + 1:])

    def test_wrong_commit_version_or_failed_host_fails(self):
        for field, value in [('source_revision', 'other'), ('version', '0.2.0'), ('status', 'failed')]:
            reports = copy.deepcopy(self.reports)
            reports[0][field] = value
            with self.subTest(field=field), self.assertRaises(ValueError):
                self.verify(reports)

    def test_uncovered_installer_fails(self):
        reports = copy.deepcopy(self.reports)
        del reports[0]['artifact_sha256']['installer.sh']
        with self.assertRaises(ValueError):
            self.verify(reports)

    def test_newest_attempt_counts_for_each_host_case(self):
        early, late = '2026-12-26T17:29:39+00:00', '2026-12-26T17:42:01+00:00'
        for report in self.reports:
            report['started_at'] = early
        failed = dict(self.reports[0], status='failed')
        rerun = dict(self.reports[0], started_at=late)
        self.verify(MODULE['latest_reports']([rerun, failed, *self.reports[1:]]))

        failed_later = dict(self.reports[0], status='failed', started_at=late)
        with self.assertRaises(ValueError):
            self.verify(MODULE['latest_reports']([failed_later, *self.reports]))

    def test_developer_machine_guard_fails_before_host_changes(self):
        with patch.dict('os.environ', {}, clear=True), self.assertRaises(RuntimeError):
            MODULE['guard']()

    def test_unrelated_failure_cannot_prove_database_rejection(self):
        result = subprocess.CompletedProcess([], 1, '', 'apt-get update failed')
        with self.assertRaisesRegex(RuntimeError, 'apt-get update failed'):
            MODULE['require_rejection'](result, 'requires an empty public schema', False)

    def test_rejection_reason_never_publishes_a_database_url(self):
        result = subprocess.CompletedProcess([], 1, '', 'failed for postgresql://admin:hunter2@db/app')
        with self.assertRaises(RuntimeError) as raised:
            MODULE['require_rejection'](result, 'requires an empty public schema', False)
        self.assertNotIn('hunter2', str(raised.exception))

    def test_a_port_held_by_the_runner_is_named(self):
        busy = 'LISTEN 0 4096 127.0.0.2:443 0.0.0.0:* users:(("outbound-proxy",pid=1808,fd=4))\n'
        with self.assertRaisesRegex(RuntimeError, r'127\.0\.0\.2:443 by outbound-proxy.*rerun this job'):
            MODULE['require_free_ports'](busy)
        with self.assertRaisesRegex(RuntimeError, r'\[::\]:80 by an unknown process'):
            MODULE['require_free_ports']('LISTEN 0 511 [::]:80 [::]:*\n')

    def test_ports_hakopod_does_not_need_are_ignored(self):
        MODULE['require_free_ports']('LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=1,fd=3))\n'
                                     'LISTEN 0 128 127.0.0.1:4430 0.0.0.0:*\n\n')

    def test_rejection_requires_expected_diagnostic_and_no_mutation(self):
        result = subprocess.CompletedProcess([], 1, '', 'requires an empty public schema')
        MODULE['require_rejection'](result, 'requires an empty public schema', False)
        with self.assertRaises(RuntimeError):
            MODULE['require_rejection'](result, 'requires an empty public schema', True)

    def test_failed_setup_page_is_stopped_so_that_it_can_clean_up(self):
        page = Mock(**{'poll.return_value': None})
        def popen(*_, stdout, **__):
            stdout.write('https://192.0.2.10:3900/#code=' + 'a' * 32); stdout.flush()
            return page
        with patch.dict(MODULE['web_install'].__globals__, WORK=self.directory), patch('subprocess.Popen', popen), \
                patch('urllib.request.urlopen', side_effect=OSError('refused')), self.assertRaisesRegex(OSError, 'refused'):
            MODULE['web_install'](self.directory, self.directory, {'version': '0.1.0', 'node_ip': '192.0.2.10'}, 'amd64')
        self.assertEqual([call[0] for call in page.method_calls if call[0] != 'poll'], ['terminate', 'wait'])


if __name__ == '__main__':
    unittest.main()
