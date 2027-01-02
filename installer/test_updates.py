"""Component updates against temporary directories: real files, archives and swaps, no services."""
import contextlib
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import signal
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import host
import maintenance
import stops
import updates as u

HERE = Path(__file__).resolve().parent
VERSION = '0.1.0-alpha.106'
OLD_IMAGE, NEW_IMAGE = 'postgres:1@sha256:old', 'postgres:2@sha256:new'


def sha(data): return hashlib.sha256(data).hexdigest()


def tool(text): return ('#!/bin/sh\necho ' + text + '\n').encode()


def archive(path, name, data):
    with tarfile.open(path, 'w:gz') as tar:
        info = tarfile.TarInfo(name); info.size, info.mode = len(data), 0o755
        tar.addfile(info, io.BytesIO(data))
    return sha(path.read_bytes())


class Host(unittest.TestCase):
    def setUp(self):
        stack = contextlib.ExitStack(); self.addCleanup(stack.close)
        self.root = root = Path(stack.enter_context(tempfile.TemporaryDirectory())).resolve()
        self.tools, self.units, self.helper, self.downloads = root / 'tools', root / 'units', root / 'maintenance', root / 'downloads'
        self.remote, self.kit = root / 'remote', root / ('hakopod_' + VERSION + '_installer')
        for path in (self.tools / 'node/bin', self.units, self.helper, self.downloads, self.remote, self.kit / 'installer', root / 'k3s/server/db'): path.mkdir(parents=True)
        for name in ('storage', 'cert-manager', 'database-controllers'): (self.kit / 'deploy' / name).mkdir(parents=True)
        # Installed by an earlier release: a helper without locks.py and downloads without a version.
        (self.tools / 'node/bin/node').write_bytes(tool('v1')); (self.tools / 'helm').write_bytes(tool('v1')); (self.tools / 'k3s').write_bytes(b'k3s 1')
        (self.helper / 'maintenance.py').write_text('old helper'); (self.helper / 'pins.json').write_text(json.dumps({name: {'arm64': {'sha256': sha(b'old ' + name.encode())}} for name in ('node', 'helm')}))
        (self.units / 'hakopod-maintenance.service').write_text('old unit')
        self.certificate = '# Hakopod\n[Service]\nProtectSystem=strict\nReadWritePaths=/etc/hakopod/dashboard-tls /run/lock\n'
        (self.units / 'hakopod-dashboard-certificate.service').write_text(self.certificate)
        (root / 'k3s/server/db/state.db').write_text('datastore')
        for name in ('node', 'helm'): (self.downloads / f'{name}-arm64.tar.gz').write_bytes(b'old ' + name.encode())
        pins = {'k3s': {'version': 'v2+k3s1', 'arm64': {'url': 'k3s', 'sha256': sha(tool('k3s v2+k3s1'))}, 'also_accepted': [{'version': 'v1+k3s1', 'arm64': sha(b'k3s 1')}]},
                'postgres': NEW_IMAGE, 'postgres_also_accepted': [OLD_IMAGE]}
        (self.remote / 'k3s').write_bytes(tool('k3s v2+k3s1'))
        for name, member in (('node', 'node-v2-linux-arm64/bin/node'), ('helm', 'linux-arm64/helm')):
            file = 'node-v2-linux-arm64.tar.gz' if name == 'node' else 'helm-v2-linux-arm64.tar.gz'
            pins[name] = {'version': 'v2', 'arm64': {'url': 'https://example.test/' + file, 'sha256': archive(self.remote / file, member, tool('v2'))}}
        for path in HERE.glob('*.py'): shutil.copyfile(path, self.kit / 'installer' / path.name)
        (self.kit / 'installer/pins.json').write_text(json.dumps(pins)); (self.kit / 'installer/hakopod-maintenance.service').write_text('new unit')
        self.calls, self.fail, self.running, self.node = [], None, 'old helper', host.digest(self.tools / 'node/bin/node')
        self.config = {'node_name': 'server', 'database_mode': 'managed'}
        patches = [(u, 'KIT', self.kit), (u, 'TOOLS', self.tools), (u, 'UNITS', self.units), (u, 'K3S_DATA', root / 'k3s'), (u, 'run', self.run_command), (u, 'read', self.read),
                   (u, 'download', self.download), (u, 'helper_health', lambda: {'helper_sha256': self.running}), (u, 'running_node', lambda: self.node), (u, 'free_space', lambda *_: None),
                   (u.locks, 'HELPER', self.helper), (u.time, 'sleep', lambda _: None), (host, 'architecture', lambda *_: 'arm64'), (host, 'write', self.write),
                   (maintenance, 'HELPER', self.helper), (maintenance, 'DOWNLOADS', self.downloads), (maintenance, 'STATE', root / 'state'), (maintenance, '__file__', str(self.kit / 'installer/maintenance.py')),
                   (maintenance, 'dashboard_health', self.dashboard), (maintenance, 'api_health', lambda: True), (maintenance, 'backup', lambda *_: self.calls.append('backup')), (u.locks, 'LEGACY_LOCK', root / 'legacy.lock'), (u.locks, 'OWNER_UID', os.getuid()), (stops, 'requested', ''), (stops, 'say', lambda _: None)]
        for target, name, value in patches: stack.enter_context(patch.object(target, name, value))
        stack.enter_context(patch.object(u.os, 'getloadavg', return_value=(0, 0, 0)))
        previous = {number: signal.getsignal(number) for number in stops.SIGNALS}
        self.addCleanup(lambda: [signal.signal(number, handler) for number, handler in previous.items()])
        self.k3s_running, self.image = 'v1+k3s1', OLD_IMAGE
        clock = iter(range(0, 10 ** 7, 20)); stack.enter_context(patch.object(u.time, 'monotonic', lambda: next(clock)))

    def write(self, path, text, mode=0o600): Path(path).write_text(text)

    def download(self, url, digest, destination, limit=0):
        data = (self.remote / url.rsplit('/', 1)[-1]).read_bytes()
        if sha(data) != digest: raise ValueError('Download checksum mismatch: ' + destination.name)
        destination.write_bytes(data)

    def dashboard(self, config):
        if self.fail == 'dashboard' and b'v2' in (self.tools / 'node/bin/node').read_bytes(): raise ConnectionRefusedError('refused')
        return True

    def run_command(self, *args, **kwargs):
        args = [str(item) for item in args]
        self.calls.append(' '.join(args[:3]) if args[0] == 'systemctl' else ' '.join(args)[-160:])
        if args[0] == 'systemctl':
            if args[1:] == ['restart', 'hakopod-maintenance'] and self.fail != 'helper': self.running = maintenance.helper_digest(self.helper)
            if args[1:] == ['restart', 'hakopod-dashboard']: self.node = host.digest(self.tools / 'node/bin/node')
            if args[1:] == ['start', 'hakopod-k3s']:
                self.k3s_running = 'v2+k3s1' if b'v2' in (self.tools / 'k3s').read_bytes() else 'v1+k3s1'
                if self.fail == 'k3s' and self.k3s_running == 'v2+k3s1': raise ValueError('systemctl failed: Job for hakopod-k3s.service failed')
            return ''
        if args[0].startswith(str(self.root)) and args[-1] in ('--version', '--short'):
            return Path(args[0]).read_text().split('echo ')[1]
        if '/readyz' in args: return 'ok'
        if 'image' in args:
            self.image = args[-2].removeprefix('postgres=')
        if 'rollout' in args and self.fail == 'database' and self.image == NEW_IMAGE: raise ValueError('kubectl failed: timed out')
        return ''

    def read(self, *args):
        if 'node' in args: return {'status': {'conditions': [{'type': 'Ready', 'status': 'True'}], 'nodeInfo': {'kubeletVersion': self.k3s_running}}}
        return {'spec': {'template': {'spec': {'containers': [{'name': 'postgres', 'image': self.image}]}}}}

    def snapshot(self):
        return {str(path.relative_to(self.root)): path.read_bytes() for base in (self.tools, self.units, self.helper, self.downloads)
                for path in base.rglob('*') if path.is_file()}

    def installed_runtime(self):
        self.run_quietly(u.runtime)
        self.calls.clear()

    def run_quietly(self, action):
        with contextlib.redirect_stdout(io.StringIO()) as output: action(self.config)
        return output.getvalue()


class RuntimeTests(Host):
    def test_replaces_node_helm_and_helper_and_keeps_the_previous_ones(self):
        self.run_quietly(u.runtime)
        self.assertIn(b'v2', (self.tools / 'node/bin/node').read_bytes()); self.assertIn(b'v2', (self.tools / 'helm').read_bytes())
        self.assertTrue((self.helper / 'locks.py').is_file()); self.assertEqual((self.units / 'hakopod-maintenance.service').read_text(), 'new unit')
        self.assertIn('RuntimeDirectory=hakopod\n', (self.units / 'hakopod-dashboard-certificate.service').read_text())
        self.assertIn(b'v1', (self.tools / 'node.previous/bin/node').read_bytes())
        self.assertEqual((self.helper.with_name('maintenance.previous') / 'maintenance.py').read_text(), 'old helper')
        restarted = {call.split()[-1] for call in self.calls if call.startswith('systemctl') and 'daemon-reload' not in call}
        self.assertEqual(restarted, {'hakopod-dashboard', 'hakopod-maintenance', 'hakopod-api'})
        # The new helper must be able to upgrade this server: K3s is still the old one.
        pins = json.loads((self.helper / 'pins.json').read_text())
        self.assertTrue(maintenance.accepted_k3s(pins, 'arm64', self.tools / 'k3s'))
        self.assertTrue(all(maintenance.cached_tool(name, pins, 'arm64') for name in ('node', 'helm')))
        self.assertEqual((self.helper.stat().st_mode & 0o777, (self.tools / 'node').stat().st_mode & 0o777), (0o755, 0o755))
        self.calls.clear()
        self.assertIn('already up to date', self.run_quietly(u.runtime))
        self.assertEqual([call for call in self.calls if call.startswith('systemctl')], ['systemctl start hakopod-api'])

    def test_a_failure_at_any_point_restores_everything(self):
        before = self.snapshot()
        for self.fail, reason in (('dashboard', 'The dashboard did not become ready'), ('helper', 'The maintenance helper did not become ready')):
            with self.subTest(fail=self.fail):
                with self.assertRaisesRegex(ValueError, reason + '.*The previous version is back in use'): self.run_quietly(u.runtime)
                after = self.snapshot()
                self.assertEqual({name: after.get(name) for name in before}, before)
                self.assertEqual(list(self.root.rglob('*.new')), [])
                self.assertEqual(self.calls[-1], 'systemctl restart hakopod-dashboard')
        self.fail = None
        self.run_quietly(u.runtime)
        self.assertTrue((self.helper / 'locks.py').is_file())

    def test_a_bad_download_changes_nothing(self):
        before = self.snapshot()
        (self.remote / 'node-v2-linux-arm64.tar.gz').write_bytes(b'tampered')
        with self.assertRaisesRegex(ValueError, 'checksum mismatch.*Nothing was changed'): self.run_quietly(u.runtime)
        self.assertEqual(self.snapshot(), before)
        self.assertFalse([call for call in self.calls if call.startswith('systemctl')])

    def test_unknown_k3s_and_a_broken_dashboard_stop_before_any_change(self):
        before = self.snapshot()
        with patch.object(maintenance, 'dashboard_health', side_effect=ConnectionRefusedError('refused')), self.assertRaisesRegex(ValueError, 'dashboard did not become ready.*Nothing was changed'):
            self.run_quietly(u.runtime)
        after = self.snapshot()
        self.assertEqual({name: after.get(name) for name in before}, before)
        self.calls.clear(); (self.tools / 'k3s').write_bytes(b'k3s custom')
        with self.assertRaisesRegex(ValueError, 'Nothing was changed'): self.run_quietly(u.runtime)
        self.assertEqual(self.calls, [])

    def test_a_stop_request_during_the_change_undoes_it(self):
        before = self.snapshot()
        def interrupted(config):
            if b'v2' in (self.tools / 'node/bin/node').read_bytes() and not self.fail:
                self.fail = 'stopped'; stops.note(signal.SIGHUP)
            return True
        with patch.object(maintenance, 'dashboard_health', side_effect=interrupted), self.assertRaisesRegex(ValueError, 'Interrupted by SIGHUP. The previous version is back'):
            self.run_quietly(u.runtime)
        after = self.snapshot()
        self.assertEqual({name: after.get(name) for name in before}, before)

    def test_a_failed_undo_is_reported(self):
        steps = u.Steps(); steps.undo.append(lambda: (_ for _ in ()).throw(ValueError('disk is gone')))
        with self.assertRaisesRegex(u.NotUndone, 'broken. Putting the previous version back also failed: disk is gone'):
            with steps: raise ValueError('broken')

    def test_exchange_without_kernel_support(self):
        first, second = self.root / 'first', self.root / 'second'
        first.write_text('1'); second.write_text('2')
        with patch.object(u.ctypes, 'CDLL', return_value=object()): u.exchange(first, second)
        self.assertEqual((first.read_text(), second.read_text()), ('2', '1'))


class ComponentTests(Host):
    def test_other_components_need_the_new_helper_first(self):
        for action in (u.k3s, u.ingress, u.cert_manager, u.database):
            with self.assertRaisesRegex(ValueError, 'Update the runtime first.*--update runtime'): self.run_quietly(action)
        self.assertEqual(self.calls, [])

    def test_k3s_update_backs_up_and_checks_the_node(self):
        self.installed_runtime()
        (u.K3S_DATA / 'agent/etc').mkdir(parents=True)
        self.run_quietly(u.k3s)
        self.assertEqual(self.k3s_running, 'v2+k3s1')
        self.assertIn('10s', (u.K3S_DATA / 'agent/etc/kubelet.conf.d/10-hakopod.conf').read_text())
        self.assertEqual((self.tools / 'k3s.previous').read_bytes(), b'k3s 1')
        backup, = (self.root / 'state').glob('backup-k3s-*'); self.assertEqual((backup / 'state.db').read_text(), 'datastore')
        self.assertEqual(self.calls[-1], 'systemctl start hakopod-api')  # it stops for good when it loses its database
        self.assertIn('installed and running', self.run_quietly(u.k3s))

    def test_k3s_updates_in_the_same_second_keep_both_backups(self):
        self.installed_runtime(); self.fail = 'k3s'
        with patch.object(u.time, 'strftime', return_value='20270102000000'):
            with self.assertRaisesRegex(ValueError, 'The previous version is back in use'): self.run_quietly(u.k3s)
            self.fail = ''; self.run_quietly(u.k3s)
        self.assertEqual(self.k3s_running, 'v2+k3s1')
        self.assertEqual([(path.name, (path / 'state.db').read_text()) for path in sorted((self.root / 'state').glob('backup-k3s-*'))],
                         [('backup-k3s-20270102000000', 'datastore'), ('backup-k3s-20270102000000-1', 'datastore')])

    def test_k3s_is_not_restarted_on_an_overloaded_server(self):
        self.installed_runtime()
        with patch.object(u.os, 'getloadavg', return_value=(2 * u.os.cpu_count() + 1, 0, 0)), self.assertRaisesRegex(ValueError, 'too busy.*Nothing was changed'):
            self.run_quietly(u.k3s)
        self.assertEqual(([call for call in self.calls if 'hakopod-k3s' in call], self.k3s_running), ([], 'v1+k3s1'))

    def test_k3s_returns_to_the_old_version_when_the_new_one_does_not_start(self):
        self.installed_runtime(); self.fail = 'k3s'
        with self.assertRaisesRegex(ValueError, 'The previous version is back in use'): self.run_quietly(u.k3s)
        self.assertEqual(((self.tools / 'k3s').read_bytes(), self.k3s_running), (b'k3s 1', 'v1+k3s1'))
        self.assertEqual([call for call in self.calls if 'hakopod-k3s' in call], ['systemctl stop hakopod-k3s', 'systemctl reset-failed hakopod-k3s', 'systemctl start hakopod-k3s'] * 2)

    def test_haproxy_is_not_replaced_when_it_could_not_start(self):
        self.installed_runtime()
        bad = {'items': [{'metadata': {'name': 'web', 'namespace': 'shop', 'annotations': {'haproxy.org/rate-limit-requests': '7'}}}]}
        with patch.object(u, 'read', lambda *args: bad if 'ingresses' in args else {}), self.assertRaisesRegex(ValueError, 'every application would lose its public traffic'):
            self.run_quietly(u.ingress)
        self.assertEqual(self.calls, [])

    def test_database_update_backs_up_and_returns_on_failure(self):
        self.installed_runtime(); self.fail = 'database'
        with self.assertRaisesRegex(ValueError, 'The previous version is back in use'): self.run_quietly(u.database)
        self.assertEqual(self.image, OLD_IMAGE)
        self.fail = None; self.run_quietly(u.database)
        self.assertEqual(self.image, NEW_IMAGE)
        self.assertEqual(self.calls.count('backup'), 2)
        # The API stops for good when its database goes away, so every switch stops and starts it.
        switches = [name for call in self.calls for name in ('stop hakopod-api', 'set image', 'start hakopod-api') if name in call]
        self.assertEqual([name for name, following in zip(switches, [*switches[1:], '']) if name != following], ['start hakopod-api', *['stop hakopod-api', 'set image', 'start hakopod-api'] * 3][0 if switches[0] == 'start hakopod-api' else 1:])
        self.image = 'postgres:custom'
        with self.assertRaisesRegex(ValueError, 'not one this release can update'): self.run_quietly(u.database)

    def test_images_are_pulled_by_their_full_name(self):
        for image, expected in ((NEW_IMAGE, 'docker.io/library/' + NEW_IMAGE), ('haproxytech/x:1@sha256:a', 'docker.io/haproxytech/x:1@sha256:a'), ('quay.io/jetstack/y:1', 'quay.io/jetstack/y:1')):
            u.pull(image); self.assertTrue(self.calls[-1].endswith(' pull ' + expected), self.calls[-1])
            # Without it, K3s looks for this file in its default data directory and stops.
            self.assertIn('crictl --config ' + str(u.K3S_DATA / 'agent/etc/crictl.yaml'), self.calls[-1])


class CommandTests(Host):
    def cli(self, *args, reply='', **kwargs):
        with patch.object(u, 'configuration', return_value=self.config), patch.object(u.os, 'geteuid', return_value=0), patch.object(u.os, 'umask'), \
                patch.object(u.locks, 'acquire', kwargs.pop('acquire', lambda *_: contextlib.nullcontext())), patch.object(u.sys, 'stdin', io.StringIO(reply)), patch.object(u, 'remaining') as remaining, \
                contextlib.redirect_stdout(io.StringIO()) as output:
            u.cli(*args, **kwargs)
        return output.getvalue(), remaining.call_count

    def test_asks_first_and_dry_run_changes_nothing(self):
        before = self.snapshot()
        self.assertIn('nothing was changed', self.cli('runtime', dry_run=True)[0])
        with self.assertRaisesRegex(SystemExit, 'Cancelled'): self.cli('runtime', reply='yes\n')
        with self.assertRaisesRegex(SystemExit, 'Choose one of'): self.cli('kernel', yes=True)
        self.assertEqual(self.snapshot(), before)
        self.assertIn('up to date', self.cli('runtime', reply='update runtime\n')[0])

    def test_a_busy_lock_is_explained(self):
        def busy(*_): raise BlockingIOError
        with self.assertRaisesRegex(SystemExit, 'Another installer'): self.cli('runtime', yes=True, acquire=busy)

    def test_a_failed_runtime_update_does_not_hide_the_finished_upgrade(self):
        with patch.object(u, 'apply', side_effect=ValueError('no route')), self.assertRaisesRegex(SystemExit, 'was upgraded and is running.*no route\nRetry with: sudo sh installer.sh --update runtime'):
            u.after_upgrade()

    def test_only_the_kit_of_the_installed_release_is_accepted(self):
        config, marker = self.root / 'config.json', self.root / 'marker.json'
        config.write_text('{}'); marker.write_text('{"completed": true}')
        with patch.object(maintenance, 'CONFIG', config), patch.object(maintenance, 'MARKER', marker):
            with patch.object(maintenance, 'current', return_value=VERSION): self.assertEqual(u.configuration(), {})
            with patch.object(maintenance, 'current', return_value='0.1.0-alpha.105'), self.assertRaisesRegex(ValueError, 'kit of the installed release'): u.configuration()
            config.write_text('{"deployment_mode": "managed-cloud"}')
            with self.assertRaisesRegex(ValueError, 'self-hosted'): u.configuration()

    def test_downloads_never_follow_a_redirect_to_plain_http(self):
        handler, request = u.HTTPSOnly(), u.urllib.request.Request('https://get.helm.sh/a')
        for address in ('http://get.helm.sh/a', 'ftp://get.helm.sh/a', 'file:///etc/passwd'):
            with self.assertRaisesRegex(ValueError, 'outside HTTPS'): handler.redirect_request(request, None, 302, '', {}, address)
        self.assertEqual(handler.redirect_request(request, None, 302, '', {}, 'https://cdn.helm.sh/a').full_url, 'https://cdn.helm.sh/a')
        # And download() uses it.
        with tempfile.TemporaryDirectory() as directory, patch.object(u.urllib.request, 'build_opener', side_effect=OSError('stop')) as opener:
            self.doCleanups()
            with self.assertRaises(OSError): u.download('https://get.helm.sh/a', 'a' * 64, Path(directory) / 'a')
            self.assertIsInstance(opener.call_args.args[0], u.HTTPSOnly)

    def test_downloads_only_come_from_the_pinned_projects(self):
        self.doCleanups()
        with tempfile.TemporaryDirectory() as directory:
            for url in ('http://nodejs.org/dist/a', 'https://nodejs.org.example.test/dist/a', 'https://github.com/other/k3s/releases/download/a'):
                with self.assertRaisesRegex(ValueError, 'Unexpected download address'): u.download(url, 'a' * 64, Path(directory) / 'a')
            class Response(io.BytesIO): pass
            with patch.object(u.urllib.request, 'build_opener') as opener:
                opener.return_value.open.side_effect = lambda *_, **__: Response(b'bytes')
                for digest, limit in (('a' * 64, 100), (sha(b'bytes'), 4)):
                    with self.assertRaises(ValueError): u.download('https://get.helm.sh/a', digest, Path(directory) / 'a', limit)
                    self.assertEqual(list(Path(directory).iterdir()), [])
                u.download('https://get.helm.sh/a', sha(b'bytes'), Path(directory) / 'a')
                self.assertEqual((Path(directory) / 'a').read_bytes(), b'bytes')


if __name__ == '__main__': unittest.main()
