"""Database relocation safety fixtures; no Kubernetes, PostgreSQL or network calls."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
from unittest.mock import patch

import relocate_database as relocate

ID = 'a' * 32
SOURCE = 'postgresql://hakopod_ext:not-a-real-secret@db.example.com:5432/hakopod?sslmode=verify-full&sslrootcert={ca}\n'
ARTIFACTS = {'server.tar.gz': '1' * 64, 'dashboard.tar.gz': '2' * 64}


class Installation(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp()).resolve()
        (self.root / 'secrets').mkdir()
        paths = dict(CONFIG='config.json', MARKER='installation.json', API_ENV='api.env', URL='database-url',
                     RUNTIME_URL='secrets/database-url', CA='database-ca.pem', PASSWORD='secrets/postgres-password',
                     DATA='postgres', BACKUPS='backups', LOCK='install.lock')
        for name, path in paths.items():
            patcher = patch.object(relocate, name, self.root / path)
            patcher.start(); self.addCleanup(patcher.stop)
        relocate.SAVED = {relocate.CONFIG: 'config.json', relocate.MARKER: 'installation.json', relocate.API_ENV: 'api.env',
                          relocate.URL: 'database-url', relocate.RUNTIME_URL: 'runtime-database-url', relocate.CA: 'database-ca.pem'}
        self.config = {'version': '0.1.0-alpha.91', 'node_name': 'node', 'deployment_mode': 'self-hosted', 'database_mode': 'external',
                       'database_url_file': '/root/url', 'database_ca_file': '/root/ca.pem', 'postgres_memory_mib': 256}
        relocate.CONFIG.write_text(json.dumps(self.config))
        self.marker = {'schema_version': 1, 'id': ID, 'completed': True, 'secrets_created': True,
                       'fingerprint': relocate.host.fingerprint(self.config, relocate.host.architecture(), ARTIFACTS)}
        relocate.MARKER.write_text(json.dumps(self.marker))
        relocate.API_ENV.write_text('HAKOPOD_LISTEN="127.0.0.1:8080"\nHAKOPOD_MANAGED_POSTGRES="false"\nHAKOPOD_ADDED_BY_UPGRADE="kept"\n')
        relocate.CA.write_text('-----BEGIN CERTIFICATE-----\n')
        for path in (relocate.URL, relocate.RUNTIME_URL):
            path.write_text(SOURCE.format(ca=relocate.CA))
            path.chmod(0o600)
        self.before = {path: path.read_bytes() for path in relocate.SAVED}
        self.plan = {'schema_version': 1, 'kind': 'hakopod-database-relocation', 'created_at': int(time.time()), 'installation': ID,
                     'from': {'host': 'db.example.com', 'port': 5432, 'database': 'hakopod', 'user': 'hakopod_ext',
                              'server_version_num': 160004, 'size_bytes': 1, 'tables': 2},
                     'to': {'existing_objects': []}, 'inputs': {'config': 'c'}, 'artifacts': ARTIFACTS}
        self.started = []
        def render(config, installation, out):
            out.mkdir(parents=True, exist_ok=True)
            (out / 'postgres.json').write_text('{"items": []}')
            (out / 'api.env').write_text('HAKOPOD_MANAGED_POSTGRES="true"\n')
        stubs = dict(make_plan=lambda **_: json.loads(json.dumps(self.plan)), render=render, kubectl=lambda *a, **k: '',
                     run=lambda *a, **k: '', units_active=lambda: ['hakopod-dashboard', 'hakopod-api'],
                     start=self.started.append, dump=self.fake_dump, restore=lambda source: 0,
                     source_psql=lambda connection, sql, timeout=600: 'public.a|3\npublic.b|5',
                     target_psql=lambda sql, database_name='hakopod', timeout=600: 'public.a|3\npublic.b|5',
                     owner=lambda *a: None, api_ready=lambda seconds=120: True, source_connection=lambda: None)
        for name, value in stubs.items():
            patcher = patch.object(relocate, name, value)
            patcher.start(); self.addCleanup(patcher.stop)
        chown = patch.object(relocate.os, 'chown'); chown.start(); self.addCleanup(chown.stop)

    def fake_dump(self, connection, config, installation, destination):
        Path(destination).write_bytes(b'PGDMP')

    def assert_untouched(self):
        for path, content in self.before.items():
            self.assertEqual(path.read_bytes(), content, path.name)

    def test_count_difference_restarts_services_on_the_external_database(self):
        with patch.object(relocate, 'target_psql', lambda *a, **k: 'public.a|3\npublic.b|4'):
            with self.assertRaisesRegex(ValueError, 'Row counts differ.*Nothing was switched'):
                relocate.apply(self.plan)
        self.assertEqual(self.started, [['hakopod-dashboard', 'hakopod-api']])
        self.assert_untouched()

    def test_dump_failure_restarts_services_on_the_external_database(self):
        def broken(*args):
            raise ValueError('pg_dump from the external database failed')
        with patch.object(relocate, 'dump', broken), self.assertRaisesRegex(ValueError, 'pg_dump.*Nothing was switched'):
            relocate.apply(self.plan)
        self.assertEqual(self.started, [['hakopod-dashboard', 'hakopod-api']])
        self.assert_untouched()

    def test_success_switches_every_installation_file_and_keeps_resume(self):
        relocate.apply(self.plan)
        config = json.loads(relocate.CONFIG.read_text())
        self.assertEqual((config['database_mode'], config['database_url_file'], config['database_ca_file']), ('managed', '', ''))
        password = relocate.PASSWORD.read_text().strip()
        for path in (relocate.URL, relocate.RUNTIME_URL):
            self.assertEqual(path.read_text(), f'postgresql://hakopod:{password}@10.43.0.20:5432/hakopod?sslmode=disable\n')
        self.assertEqual(relocate.API_ENV.read_text(), 'HAKOPOD_LISTEN="127.0.0.1:8080"\nHAKOPOD_ADDED_BY_UPGRADE="kept"\nHAKOPOD_MANAGED_POSTGRES="true"\n')
        self.assertFalse(relocate.CA.exists())
        marker = json.loads(relocate.MARKER.read_text())
        self.assertEqual(marker['database_files'], {str(path): relocate.host.digest(path) for path in (relocate.URL, relocate.RUNTIME_URL)})
        self.assertEqual(marker['fingerprint'], relocate.host.fingerprint(config, relocate.host.architecture(), ARTIFACTS))
        saved = next(relocate.BACKUPS.glob('relocation-*'))
        for path, name in relocate.SAVED.items():
            self.assertEqual((saved / name).read_bytes(), self.before[path])
        self.assertIn('install -m 0600 ' + str(saved) + '/config.json /etc/hakopod/config.json', (saved / 'ROLLBACK.txt').read_text())
        self.assertEqual(self.started, [['hakopod-dashboard', 'hakopod-api']])

    def test_without_artifact_record_the_fingerprint_is_left_alone(self):
        self.plan['artifacts'] = None
        relocate.apply(self.plan)
        self.assertEqual(json.loads(relocate.MARKER.read_text())['fingerprint'], self.marker['fingerprint'])

    def test_switch_failure_restores_the_saved_files(self):
        real = relocate.host.write
        calls = []
        def write(path, content, mode=0o600):
            calls.append(path)
            if Path(path) == relocate.API_ENV and calls.count(path) == 1:
                raise OSError('disk full')
            return real(path, content, mode)
        with patch.object(relocate.host, 'write', write), self.assertRaisesRegex(ValueError, 'Switching files failed'):
            relocate.apply(self.plan)
        self.assert_untouched()
        self.assertEqual(self.started, [['hakopod-dashboard', 'hakopod-api']])

    def test_expired_or_changed_plans_are_refused_before_any_change(self):
        expired = dict(self.plan, created_at=int(time.time()) - 1801)
        with patch.object(relocate, 'make_plan') as make, self.assertRaisesRegex(ValueError, 'expired'):
            relocate.apply(expired)
        make.assert_not_called()
        changed = json.loads(json.dumps(self.plan)); changed['inputs'] = {'config': 'other'}
        with self.assertRaisesRegex(ValueError, 'changed since the plan was reviewed'):
            relocate.apply(changed)
        self.assertEqual(self.started, [])
        self.assertFalse(relocate.BACKUPS.exists())
        self.assert_untouched()

    def test_plan_refuses_installations_that_are_not_external(self):
        relocate.CONFIG.write_text(json.dumps(dict(self.config, database_mode='managed')))
        with patch.object(relocate.os, 'geteuid', return_value=0), self.assertRaisesRegex(ValueError, 'only external can move'):
            Installation.real_make_plan()

    def test_existing_plan_file_is_not_overwritten(self):
        path = self.root / 'plan.json'; path.write_text('{}')
        with self.assertRaisesRegex(ValueError, 'already exists'):
            relocate.write_plan(path, {})
        self.assertEqual(path.read_text(), '{}')


Installation.real_make_plan = staticmethod(relocate.make_plan)


class Dump(unittest.TestCase):
    def test_credentials_travel_on_stdin_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            ca = Path(tmp).resolve() / 'ca.pem'; ca.write_text('-----BEGIN CERTIFICATE-----\n')
            connection = relocate.database.parse_url(SOURCE.format(ca=ca).strip(), 'external')
            calls = []
            def run(args, *, input=None, stdout=None, **kwargs):
                calls.append((args, input))
                if stdout is not None and hasattr(stdout, 'write'):
                    stdout.write(b'PGDMP')
                return ''
            with patch.object(relocate, 'run', run), patch.object(relocate, 'kubectl', lambda *a, **k: calls.append((list(a), k.get('input'))) or ''), \
                    patch.object(relocate.subprocess, 'run'):
                relocate.dump(connection, {'node_name': 'node'}, ID, Path(tmp) / 'external.dump')
            for args, data in calls:
                self.assertNotIn('not-a-real-secret', ' '.join(map(str, args)))
            stdin = [data for args, data in calls if data and b'not-a-real-secret' in data]
            self.assertEqual(len(stdin), 1)
            self.assertIn(b"cat > /tmp/ca.pem <<'HAKOPOD_CA_END'\n-----BEGIN CERTIFICATE-----\nHAKOPOD_CA_END\n", stdin[0])
            self.assertIn(b"PGSSLROOTCERT=/tmp/ca.pem", stdin[0])
            pod = [json.loads(data) for args, data in calls if args[:1] == ['create']][0]
            self.assertNotIn('not-a-real-secret', json.dumps(pod))
            self.assertEqual((Path(tmp) / 'external.dump').stat().st_mode & 0o777, 0o600)

    def test_only_pg_attver_column_options_are_left_out_of_the_schema(self):
        schema = ('CREATE TABLE public.a (id integer);\n'
                  'ALTER TABLE ONLY public.a ALTER COLUMN id SET (pg_attver=32508520);\n'
                  'ALTER TABLE ONLY public.a ALTER COLUMN id SET (n_distinct=5);\n'
                  "COMMENT ON TABLE public.a IS 'SET (pg_attver=1);';\n")
        calls = []
        def run(args, *, input=None, stdin=None, **kwargs):
            calls.append((args, input, stdin))
            if args[-1].startswith('wc -c'):
                return '5\n'
            return schema if '--section=pre-data' in args else ''
        with tempfile.TemporaryDirectory() as tmp:
            archive = Path(tmp) / 'a.dump'; archive.write_bytes(b'PGDMP')
            with patch.object(relocate, 'run', run), patch.object(relocate, 'target_psql', lambda *a, **k: ''), \
                    patch.object(relocate.subprocess, 'run') as cleanup:
                self.assertEqual(relocate.restore(archive), 1)
        # Only cat ever reads from stdin, so no command can stop reading early.
        for args, data, stdin in calls:
            if data is not None or stdin is not None:
                self.assertTrue(args[-1].startswith('umask 077; cat > '), args)
        schema_copy = [data for args, data, stdin in calls if args[-1].endswith(relocate.STAGED_SCHEMA)][0].decode()
        self.assertNotIn('pg_attver=32508520', schema_copy)
        self.assertIn('SET (n_distinct=5)', schema_copy)
        self.assertIn("IS 'SET (pg_attver=1);'", schema_copy)
        data = [args for args, *_ in calls if '--section=data' in args][0]
        self.assertEqual(data[-1], relocate.STAGED_DUMP)
        self.assertIn('--single-transaction', data)
        self.assertIn(relocate.STAGED_DUMP, cleanup.call_args.args[0])

    def test_an_incomplete_copy_stops_before_any_restore(self):
        calls = []
        def run(args, **kwargs):
            calls.append(args)
            return '4\n' if args[-1].startswith('wc -c') else ''
        with tempfile.TemporaryDirectory() as tmp:
            archive = Path(tmp) / 'a.dump'; archive.write_bytes(b'PGDMP')
            with patch.object(relocate, 'run', run), patch.object(relocate, 'target_psql', lambda *a, **k: ''), \
                    patch.object(relocate.subprocess, 'run'), self.assertRaisesRegex(ValueError, 'incomplete'):
                relocate.restore(archive)
        self.assertFalse(any('pg_restore' in args for args in calls))

    def test_counts_keep_names_with_separators(self):
        self.assertEqual(relocate.counts('public.a|3\npublic.odd|name|10'), {'public.a': 3, 'public.odd|name': 10})


if __name__ == '__main__':
    unittest.main()
