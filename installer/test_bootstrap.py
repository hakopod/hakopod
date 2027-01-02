"""Bootstrap verification and real pipe/terminal handoff without host changes."""
import hashlib
import contextlib
import io
import json
import os
from pathlib import Path
import platform
import select
import signal
import subprocess
import sys
import tarfile
import tempfile
import time
import types
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / 'scripts/installer.sh'
SOURCE = SCRIPT.read_text().split("<<'HAKOPOD_BOOTSTRAP_PY'\n", 1)[1].split('\nHAKOPOD_BOOTSTRAP_PY', 1)[0]
bootstrap = types.ModuleType('hakopod_bootstrap')
exec(compile(SOURCE, str(SCRIPT), 'exec'), bootstrap.__dict__)


class BootstrapTest(unittest.TestCase):
    def test_upgrade_preflight_failure_is_returned_without_running_upgrade(self):
        with tempfile.TemporaryDirectory() as temporary, contextlib.ExitStack() as stack:
            target = '0.1.0-alpha.10'
            names = [f'hakopod_{target}_{kind}.tar.gz' for kind in ('installer', 'linux_amd64', 'dashboard')] + ['upgrade.json']
            def extract(source, destination, root):
                helper = destination / root / 'installer/maintenance.py'
                helper.parent.mkdir(parents=True)
                helper.write_text("# supports '--check-upgrade'\n")
            stack.enter_context(patch.object(bootstrap, 'architecture', return_value='amd64'))
            stack.enter_context(patch.object(bootstrap.os, 'geteuid', return_value=0))
            stack.enter_context(patch.object(bootstrap.shutil, 'which', return_value='/bin/bash'))
            downloads = stack.enter_context(patch.object(bootstrap, 'download'))
            stack.enter_context(patch.object(bootstrap, 'checksums', return_value=dict.fromkeys(names, 'a'*64)))
            stack.enter_context(patch.object(bootstrap, 'extract_kit', side_effect=extract))
            run = stack.enter_context(patch.object(bootstrap.subprocess, 'run', return_value=types.SimpleNamespace(returncode=17)))
            self.assertEqual(bootstrap.main(['--upgrade', '--version', target, '--yes']), 17)
            self.assertEqual(run.call_count, 1)
            self.assertIn('--check-upgrade', run.call_args.args[0])
            self.assertFalse(any('linux_amd64' in call.args[0] or 'dashboard.tar.gz' in call.args[0] for call in downloads.call_args_list))

    def test_upgrade_dry_run_requires_successful_compatibility_check(self):
        for supported, returncode in [(True, 0), (True, 17), (False, 0)]:
            with self.subTest(supported=supported, returncode=returncode), tempfile.TemporaryDirectory() as temporary, contextlib.ExitStack() as stack:
                target = '0.1.0-alpha.38'
                names = [f'hakopod_{target}_installer.tar.gz', 'upgrade.json']
                def extract(source, destination, root):
                    helper = destination / root / 'installer/maintenance.py'
                    helper.parent.mkdir(parents=True)
                    helper.write_text("# supports '--check-upgrade'\n" if supported else '# older helper\n')
                stack.enter_context(patch.object(bootstrap, 'architecture', return_value='amd64'))
                stack.enter_context(patch.object(bootstrap.shutil, 'which', return_value='/bin/bash'))
                downloads = stack.enter_context(patch.object(bootstrap, 'download'))
                stack.enter_context(patch.object(bootstrap, 'checksums', return_value=dict.fromkeys(names, 'a'*64)))
                stack.enter_context(patch.object(bootstrap, 'extract_kit', side_effect=extract))
                run = stack.enter_context(patch.object(bootstrap.subprocess, 'run', return_value=types.SimpleNamespace(returncode=returncode)))
                output = stack.enter_context(contextlib.redirect_stdout(io.StringIO()))
                if supported:
                    self.assertEqual(bootstrap.main(['--upgrade', '--version', target, '--dry-run']), returncode or None)
                    self.assertEqual(run.call_count, 1)
                    self.assertIn('--check-upgrade', run.call_args.args[0])
                    self.assertNotIn('--upgrade', run.call_args.args[0])
                    self.assertEqual('No services were stopped' in output.getvalue(), returncode == 0)
                else:
                    with self.assertRaisesRegex(ValueError, 'cannot check upgrade compatibility'):
                        bootstrap.main(['--upgrade', '--version', target, '--dry-run'])
                    run.assert_not_called()
                self.assertFalse(any('linux_' in call.args[0] or 'dashboard.tar.gz' in call.args[0] for call in downloads.call_args_list))

    def release(self, value, prerelease=True, draft=False):
        names = ['SHA256SUMS', 'installer.sh'] + ['hakopod_' + value + '_' + part + '.tar.gz'
                 for part in ('installer', 'dashboard', 'linux_amd64', 'linux_arm64')]
        return dict(tag_name='v' + value, draft=draft, prerelease=prerelease, assets=[{'name': name} for name in names])

    def test_release_selection_uses_complete_published_versions(self):
        releases = [self.release('0.1.0-alpha.9'), self.release('0.1.0-alpha.10'), self.release('0.1.0-alpha.11', draft=True)]
        incomplete = self.release('0.1.0-alpha.12'); incomplete['assets'].pop()
        releases.append(incomplete)
        self.assertEqual(bootstrap.release_version(releases), '0.1.0-alpha.10')
        releases += [self.release('0.1.0', prerelease=False), self.release('0.2.0-beta.1')]
        self.assertEqual(bootstrap.release_version(releases), '0.1.0')
        for invalid in ([], {}, [incomplete], [self.release('../escape')]):
            with self.assertRaises(ValueError): bootstrap.release_version(invalid)

    def test_discovery_failure_does_not_use_packaged_version(self):
        with tempfile.TemporaryDirectory() as directory, patch.object(bootstrap, 'download', side_effect=OSError('unavailable')):
            with self.assertRaisesRegex(ValueError, 'no old version was selected'):
                bootstrap.latest_version(Path(directory))

    def test_platform_and_version_rejection(self):
        self.assertEqual(bootstrap.architecture('Linux', 'x86_64'), 'amd64')
        for arch in ('aarch64', 'arm64'):
            self.assertEqual(bootstrap.architecture('Linux', arch), 'arm64')
        for system, arch in [('Darwin', 'arm64'), ('Linux', 'i686'), ('Windows', 'AMD64')]:
            with self.assertRaises(ValueError): bootstrap.architecture(system, arch)
        for version in ('../latest', 'latest', 'v0.1.0', '0.1.0;id', '0.1.0\n', '01.2.3', '0.1', '0.1.0-alpha..1'):
            with self.assertRaises(ValueError): bootstrap.version(version)
        self.assertEqual(bootstrap.version('0.1.0-alpha.1'), '0.1.0-alpha.1')

    def test_checksum_inventory_is_strict(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'SHA256SUMS'
            line = 'a' * 64 + '  artifact.tar.gz\n'
            path.write_text(line)
            self.assertEqual(bootstrap.checksums(path), {'artifact.tar.gz': 'a' * 64})
            for data in ('', line * 2, 'a' * 64 + '  ../escape\n', 'b' * 63 + '  artifact.tar.gz\n'):
                path.write_text(data)
                with self.assertRaises(ValueError): bootstrap.checksums(path)

    def test_bounded_verified_https_download(self):
        class Response(io.BytesIO):
            headers = {}
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'archive'
            with self.assertRaises(ValueError): bootstrap.download('http://example.com/a', path, 10)
            with patch.object(bootstrap.urllib.request, 'build_opener') as opener:
                for limit, expected in [(2, None), (32, '0' * 64)]:
                    opener.return_value.open.return_value = Response(b'bytes')
                    with self.assertRaises(ValueError): bootstrap.download('https://example.com/a', path, limit, expected)
                    self.assertFalse(path.exists())
                opener.return_value.open.return_value = Response(b'bytes')
                bootstrap.download('https://example.com/a', path, 32, hashlib.sha256(b'bytes').hexdigest())
                self.assertEqual(path.read_bytes(), b'bytes')
        redirect = bootstrap.HTTPSRedirect()
        with self.assertRaises(ValueError): redirect.redirect_request(None, None, 302, '', {}, 'http://example.com/a')

    def test_kit_rejects_traversal_links_and_bombs(self):
        for name, kind, size in [('../escape', tarfile.REGTYPE, 0), ('kit/escape', tarfile.SYMTYPE, 0),
                                  ('kit/escape', tarfile.LNKTYPE, 0), ('kit/escape', tarfile.FIFOTYPE, 0),
                                  ('kit/large', tarfile.REGTYPE, 33 * bootstrap.MIB)]:
            with self.subTest(name=name, kind=kind, size=size), tempfile.TemporaryDirectory() as directory:
                source = Path(directory) / 'kit.tar.gz'
                # A header alone is sufficient: the bound must reject before reading payload.
                import gzip
                info = tarfile.TarInfo(name); info.type = kind; info.size = size; info.linkname = '/tmp/escape'
                with gzip.open(source, 'wb') as stream: stream.write(info.tobuf() + b'\0' * 1024)
                with self.assertRaises(ValueError): bootstrap.extract_kit(source, Path(directory) / 'out', 'kit')
                self.assertFalse((Path(directory) / 'escape').exists())

    def fixtures(self, directory, arch='amd64', release_version=None, setup_page=True):
        assets = directory / 'assets'; assets.mkdir()
        version = release_version or bootstrap.DEFAULT_VERSION
        kit = 'hakopod_' + version + '_installer'
        installer = b'''#!/usr/bin/env bash
set -eu
printf 'FIXTURE INSTALLER'
printf ' <%s>' "$@"
printf '\\n'
if [ -t 0 ]; then printf 'TTY INPUT: '; IFS= read -r reply; printf 'TTY RECEIVED %s\\n' "$reply"; fi
'''
        page = b'''import os, signal, sys
print('FIXTURE SETUP PAGE' + ''.join(' <' + value + '>' for value in sys.argv[1:]), flush=True)
print('BLOCKED', sorted(map(int, signal.pthread_sigmask(signal.SIG_BLOCK, []))), flush=True)
sys.exit(int(os.environ.get('FIXTURE_CHECK', 0)) if '--check' in sys.argv else 0)
'''
        members = [('scripts/install.sh', installer), ('installer/host.py', b'# fixture')] + ([('installer/web.py', page)] if setup_page else [])
        with tarfile.open(assets / (kit + '.tar.gz'), 'w:gz') as archive:
            for name, value in members:
                info = tarfile.TarInfo(kit + '/' + name); info.size = len(value); info.mode = 0o644
                archive.addfile(info, io.BytesIO(value))
        for name in ('linux_' + arch, 'dashboard'):
            (assets / ('hakopod_' + version + '_' + name + '.tar.gz')).write_bytes(b'verified fixture')
        (assets / 'SHA256SUMS').write_text(''.join(hashlib.sha256(path.read_bytes()).hexdigest() + '  ' + path.name + '\n'
            for path in sorted(assets.iterdir())))
        (assets / 'releases.json').write_text(json.dumps([self.release(version)]))
        # Redirect the real bootstrap's network only inside its test subprocess.
        hook = directory / 'hook.py'
        hook.write_text('''import io, os, platform, time, urllib.request
from pathlib import Path
platform.system = lambda: 'Linux'
platform.machine = lambda: os.environ['FIXTURE_ARCH']
os.geteuid = lambda: 0
class Response(io.BytesIO):
    headers = {}
class Opener:
    def open(self, request, timeout):
        if 'FIXTURE_STALL' in os.environ and request.full_url.endswith('_dashboard.tar.gz'):
            print('STALLED', flush=True); time.sleep(30)
        name = 'releases.json' if request.full_url.startswith('https://api.github.com/') else request.full_url.rsplit('/', 1)[-1]
        return Response((Path(os.environ['FIXTURE_ASSETS']) / name).read_bytes())
urllib.request.build_opener = lambda *args: Opener()
''')
        # Ensure the script chooses this interpreter even on machines with several Pythons.
        bin_dir = directory / 'bin'; bin_dir.mkdir()
        (directory / 'tmp').mkdir()
        # The bootstrap ignores PYTHON* variables, so this stand-in loads the hook before it.
        stand_in = bin_dir / 'python3'
        stand_in.write_text(f'''#!/bin/sh
if [ "$1 $2" = '-I -' ]; then shift 2; exec '{sys.executable}' -I -c 'import sys; exec(open("{hook}").read()); exec(compile(sys.stdin.read(), "bootstrap", "exec"))' "$@"; fi
exec '{sys.executable}' "$@"
''')
        stand_in.chmod(0o755)
        env = dict(os.environ, TMPDIR=str(directory / 'tmp'), FIXTURE_ASSETS=str(assets), FIXTURE_ARCH='x86_64' if arch == 'amd64' else 'aarch64',
                   BOOTSTRAP=str(SCRIPT), PATH=str(bin_dir) + os.pathsep + os.environ['PATH'])
        return assets, env

    def test_extended_tar_header_cannot_bypass_decompression_bound(self):
        import gzip
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / 'kit.tar.gz'
            info = tarfile.TarInfo('pax'); info.type = tarfile.XHDTYPE; info.size = 41 * bootstrap.MIB
            with gzip.open(source, 'wb') as stream:
                stream.write(info.tobuf())
                for _ in range(41): stream.write(b'\0' * bootstrap.MIB)
            with self.assertRaisesRegex(ValueError, 'decompression bounds'):
                bootstrap.extract_kit(source, Path(temporary) / 'out', 'kit')

    def test_pipe_without_terminal_requires_explicit_inputs_before_download(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            _, env = self.fixtures(directory)
            result = subprocess.run(['sh', '-c', 'cat "$BOOTSTRAP" | sh -s -- --dry-run'], env=env,
                capture_output=True, text=True, start_new_session=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('/dev/tty', result.stderr)
            self.assertNotIn('Downloading', result.stdout)

    def test_corruption_prevents_execution_and_flags_reach_host_installer(self):
        for arch in ('amd64', 'arm64'):
            with self.subTest(arch=arch), tempfile.TemporaryDirectory() as temporary:
                directory = Path(temporary)
                assets, env = self.fixtures(directory, arch)
                (assets / 'releases.json').unlink()  # Explicit pins must work without release discovery.
                env['FIXTURE_ARCH'] = 'x86_64' if arch == 'amd64' else 'aarch64'
                config = directory / 'config.json'; config.write_text(json.dumps({'version': bootstrap.DEFAULT_VERSION}))
                args = ['sh', str(SCRIPT), '--config', str(config), '--dry-run', '--resume', '--yes']
                result = subprocess.run(args, env=env, capture_output=True, text=True, start_new_session=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                for flag in ('<--resume>', '<--dry-run>', '<--yes>', '<--version> <' + bootstrap.DEFAULT_VERSION + '>', '<--arch> <' + arch + '>'):
                    self.assertIn(flag, result.stdout)
                next(assets.glob('*_linux_*.tar.gz')).write_bytes(b'corrupt')
                result = subprocess.run(args, env=env, capture_output=True, text=True, start_new_session=True, timeout=10)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('checksum mismatch', result.stderr)
                self.assertNotIn('FIXTURE INSTALLER', result.stdout)

    def piped(self, env, *arguments):
        """The published one-line command, without any terminal."""
        return subprocess.run(['sh', '-c', 'cat "$BOOTSTRAP" | sh -s -- "$@"', 'sh', *arguments], env=env,
                              capture_output=True, text=True, start_new_session=True, timeout=20)

    def test_setup_page_is_the_default_and_needs_no_terminal(self):
        version = bootstrap.DEFAULT_VERSION
        for arguments, port in ((), 3000), (('--web',), 3000), (('--version', version), 3000), (('--web-port', '3900'), 3900), (('--web', '--web-port', '3900', '--version', version), 3900):
            with self.subTest(arguments=arguments), tempfile.TemporaryDirectory() as temporary:
                _, env = self.fixtures(Path(temporary))
                result = self.piped(env, *arguments)
                self.assertEqual(result.returncode, 0, result.stderr)
                pages = [line for line in result.stdout.splitlines() if 'FIXTURE SETUP PAGE' in line]
                self.assertEqual(['<--check>' in line for line in pages], [True, False])
                self.assertIn(f'<--arch> <amd64> <--version> <{version}> <--web-port> <{port}>', pages[1])
                self.assertNotIn('FIXTURE INSTALLER', result.stdout)

    def test_setup_page_check_stops_before_the_large_downloads(self):
        with tempfile.TemporaryDirectory() as temporary:
            assets, env = self.fixtures(Path(temporary))
            next(assets.glob('*_dashboard.tar.gz')).unlink()  # not needed yet
            result = self.piped(dict(env, FIXTURE_CHECK='7'))
            self.assertEqual((result.returncode, result.stdout.count('FIXTURE SETUP PAGE')), (7, 1))

    def test_setup_page_takes_over_the_downloads(self):
        # The page may outlive its terminal, so only the page can know when to remove them.
        with tempfile.TemporaryDirectory() as temporary:
            _, env = self.fixtures(Path(temporary))
            output = self.piped(env).stdout.splitlines()
            pages = [line for line in output if 'FIXTURE SETUP PAGE' in line]
            # A signal during the hand-over waits until the page can remove the downloads.
            self.assertEqual([line for line in output if 'BLOCKED' in line], ['BLOCKED []', f'BLOCKED {sorted(map(int, (signal.SIGHUP, signal.SIGINT, signal.SIGTERM)))}'])
            self.assertEqual(['<--own-artifacts>' in line for line in pages], [False, True])
            directory, = (Path(temporary) / 'tmp').iterdir()
            self.assertIn(f'<--artifact-dir> <{directory}>', pages[1])
            self.assertTrue((directory / 'SHA256SUMS').is_file())

    def test_stopping_the_download_leaves_nothing_behind(self):
        for number in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
            with self.subTest(number=number), tempfile.TemporaryDirectory() as temporary:
                _, env = self.fixtures(Path(temporary))
                process = subprocess.Popen(['sh', '-c', 'cat "$BOOTSTRAP" | sh'], env=dict(env, FIXTURE_STALL='yes'), start_new_session=True,
                                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                while 'STALLED' not in (line := process.stdout.readline()): self.assertTrue(line)
                self.assertTrue(list((Path(temporary) / 'tmp').iterdir()))
                os.killpg(process.pid, number)
                _, errors = process.communicate(timeout=10)  # until every process has ended
                self.assertNotIn('Traceback', errors)
                self.assertEqual(list((Path(temporary) / 'tmp').iterdir()), [])

    def test_setup_page_still_requires_verified_artifacts(self):
        with tempfile.TemporaryDirectory() as temporary:
            assets, env = self.fixtures(Path(temporary))
            next(assets.glob('*_dashboard.tar.gz')).write_bytes(b'corrupt')
            result = self.piped(env)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('checksum mismatch', result.stderr)
            self.assertEqual(result.stdout.count('FIXTURE SETUP PAGE'), 1)

    def test_other_options_never_open_the_setup_page(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            _, env = self.fixtures(directory)
            config = directory / 'config.json'; config.write_text(json.dumps({'version': bootstrap.DEFAULT_VERSION}))
            for arguments in (('--config', str(config), '--yes'), ('--config', str(config), '--resume', '--yes'), ('--config', str(config), '--dry-run'),
                              ('--terminal', '--config', str(config), '--yes')):
                result = self.piped(env, *arguments)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn('FIXTURE INSTALLER', result.stdout)
                self.assertNotIn('SETUP PAGE', result.stdout)
            for arguments, message in ((('--terminal',), '/dev/tty'), (('--dry-run',), '/dev/tty'), (('--yes',), '--config'), (('--resume',), '--config'),
                                       (('--config', str(config)), '/dev/tty'), (('--upgrade',), '/dev/tty')):
                result = self.piped(env, *arguments)
                self.assertNotEqual(result.returncode, 0, arguments)
                self.assertIn(message, result.stderr)
                self.assertNotIn('SETUP PAGE', result.stdout)

    def test_contradicting_options_fail_before_any_work(self):
        for page in (('--web',), ('--web-port', '3900')):
            for other in (('--terminal',), ('--config', 'x.json'), ('--yes',), ('--resume',), ('--upgrade',), ('--dry-run',)):
                for arguments in ((*page, *other), (*other, *page)):
                    result = subprocess.run(['sh', str(SCRIPT), *arguments], capture_output=True, text=True, timeout=10)
                    self.assertEqual((result.returncode, result.stdout), (1, ''), arguments)
                    self.assertIn(page[0] + ' cannot be combined with ' + other[0], result.stderr)
        for port in ('', '0', '3000x', '-1', '123456', '--web'):
            self.assertNotEqual(subprocess.run(['sh', str(SCRIPT), '--web-port', port], capture_output=True, timeout=10).returncode, 0, port)

    def test_update_uses_the_kit_of_the_installed_release(self):
        installed = '0.1.0-alpha.106'
        for arguments, supported, message in (
                (['--yes'], True, None), (['--dry-run'], True, None), (['--yes', '--version', installed], True, None),
                (['--yes', '--version', '0.1.0-alpha.107'], True, 'uses the installed release, ' + installed),
                (['--yes'], False, 'nothing was changed. Upgrade first')):
            with self.subTest(arguments=arguments, supported=supported), contextlib.ExitStack() as stack:
                def extract(source, destination, root):
                    folder = destination / root / 'installer'
                    folder.mkdir(parents=True)
                    for name in ('maintenance.py', *(['updates.py'] if supported else [])): (folder / name).touch()
                stack.enter_context(patch.object(bootstrap, 'installed_version', return_value=installed))
                stack.enter_context(patch.object(bootstrap, 'architecture', return_value='amd64'))
                stack.enter_context(patch.object(bootstrap.os, 'geteuid', return_value=0))
                stack.enter_context(patch.object(bootstrap.shutil, 'which', return_value='/bin/bash'))
                downloads = stack.enter_context(patch.object(bootstrap, 'download'))
                stack.enter_context(patch.object(bootstrap, 'checksums', return_value={f'hakopod_{installed}_installer.tar.gz': 'a' * 64}))
                stack.enter_context(patch.object(bootstrap, 'extract_kit', side_effect=extract))
                stack.enter_context(patch.object(bootstrap, 'open_terminal', return_value=io.StringIO()))
                run = stack.enter_context(patch.object(bootstrap.subprocess, 'run', return_value=types.SimpleNamespace(returncode=3)))
                stack.enter_context(contextlib.redirect_stdout(io.StringIO()))
                if message:
                    with self.assertRaisesRegex(ValueError, message): bootstrap.main(['--update', 'k3s', *arguments])
                    run.assert_not_called()
                    continue
                self.assertEqual(bootstrap.main(['--update', 'k3s', *arguments]), 3)
                command = run.call_args.args[0]
                self.assertEqual((command[-3:], command[1:3]), (['--update', 'k3s', arguments[0]], ['-E', '-s']))
                self.assertTrue(all(installed in call.args[0] for call in downloads.call_args_list))

    def test_update_arguments_are_checked_before_any_work(self):
        for arguments, message in ((('--update',), 'requires a value'), (('--update', 'helm'), '--update takes'), (('--update', '--yes'), 'requires a value'),
                                   (('--update', 'runtime', '--upgrade'), 'cannot be combined'), (('--upgrade', '--update', 'runtime'), 'cannot be combined'),
                                   (('--web', '--update', 'runtime'), 'cannot be combined')):
            result = subprocess.run(['sh', str(SCRIPT), *arguments], capture_output=True, text=True, timeout=10)
            self.assertEqual((result.returncode, result.stdout), (1, ''), arguments)
            self.assertIn(message, result.stderr)

    def test_unfinished_installation_selects_its_own_release(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            self.assertEqual(bootstrap.unfinished_config(root), {})
            (root / 'config.json').write_text('{"version": "0.1.0-alpha.9"}')
            for completed, expected in ((True, {}), (False, {'version': '0.1.0-alpha.9'})):
                (root / 'installation.json').write_text(json.dumps({'completed': completed}))
                self.assertEqual(bootstrap.unfinished_config(root), expected)
            (root / 'installation.json').write_text('{')
            with self.assertRaisesRegex(ValueError, 'installation record'): bootstrap.unfinished_config(root)

    def test_older_release_without_a_setup_page_fails_clearly_without_a_terminal(self):
        with tempfile.TemporaryDirectory() as temporary:
            _, env = self.fixtures(Path(temporary), setup_page=False)
            result = self.piped(env, '--version', bootstrap.DEFAULT_VERSION)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('has no setup page', result.stdout)
            self.assertIn('/dev/tty', result.stderr)
            self.assertNotIn('FIXTURE INSTALLER', result.stdout)

    @unittest.skipUnless(os.name == 'posix', 'PTY test requires POSIX')
    def test_terminal_questions_read_controlling_terminal(self):
        for arguments, setup_page in (('--dry-run',), True), (('--terminal',), True), (('--version', '0.1.0-alpha.99'), False):
            with self.subTest(arguments=arguments): self.answer_in_terminal(arguments, setup_page)

    def answer_in_terminal(self, arguments, setup_page):
        import fcntl
        import pty
        import termios
        with tempfile.TemporaryDirectory() as temporary:
            _, env = self.fixtures(Path(temporary), release_version='0.1.0-alpha.99', setup_page=setup_page)
            env['FIXTURE_ARCH'] = 'x86_64'
            master, slave = pty.openpty()
            def session():
                os.setsid()
                fcntl.ioctl(0, termios.TIOCSCTTY, 0)
            process = subprocess.Popen(['sh', '-c', 'cat "$BOOTSTRAP" | sh -s -- "$@"', 'sh', *arguments], env=env,
                stdin=slave, stdout=slave, stderr=slave, preexec_fn=session)
            os.close(slave)
            output, replied, deadline = b'', False, time.monotonic() + 10
            try:
                while time.monotonic() < deadline:
                    if select.select([master], [], [], 0.1)[0]:
                        try: data = os.read(master, 8192)
                        except OSError: break
                        if not data: break
                        output += data
                        if b'TTY INPUT:' in output and not replied:
                            os.write(master, b'fixture-reply\n'); replied = True
                    if process.poll() is not None: break
                self.assertEqual(process.wait(timeout=2), 0, output.decode())
                self.assertIn(b'TTY RECEIVED fixture-reply', output)
                self.assertIn(b'Downloading Hakopod 0.1.0-alpha.99', output)
                self.assertNotIn(b'FIXTURE SETUP PAGE', output)
                self.assertEqual(b'has no setup page' in output, not setup_page)
            finally:
                if process.poll() is None: process.kill(); process.wait()
                os.close(master)


class IsolationTest(unittest.TestCase):
    """Root scripts must not load or run anything from the current directory or PYTHON* variables."""
    SCRIPTS = ('scripts/installer.sh', 'scripts/install.sh')
    # A release publishes this one beside the installer kit, so only a source checkout has it.
    if (ROOT / 'release/build-installer.py').is_file(): SCRIPTS += ('scripts/install-database-controllers.sh',)

    def run_planted(self, *command, path_prefix='', python=True):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            marker = directory / 'planted-code-ran'
            for name in ('json', 'argparse', 'pathlib', 'sys', 'base64', 'sitecustomize', 'usercustomize'):
                (directory / (name + '.py')).write_text(f'open({str(marker)!r}, "a").write({name!r} + " ")\n')
            for name in ('python3', 'uname', 'dirname', 'curl', 'id'):
                (directory / name).write_text(f'#!/bin/sh\nprintf "%s " {name} >> "{marker}"\n')
                (directory / name).chmod(0o755)
            env = dict(os.environ, PATH=path_prefix + os.environ['PATH'], PYTHONDONTWRITEBYTECODE='1')
            if python: env['PYTHONPATH'] = str(directory)
            result = subprocess.run(command, cwd=directory, env=env, capture_output=True, text=True, stdin=subprocess.DEVNULL,
                                    start_new_session=True, timeout=30)
            return result, marker.read_text() if marker.exists() else ''

    def test_planted_modules_and_programs_are_never_used(self):
        config = ROOT / 'installer/example.json'
        for command, expected in (
                (('sh', str(ROOT / self.SCRIPTS[0]), '--yes'), 'Hakopod installer:'),
                (('bash', str(ROOT / self.SCRIPTS[1]), '--artifact-dir', '.', '--config', str(config), '--dry-run', '--version', 'other'), 'version does not match'),
                (('bash', str(ROOT / self.SCRIPTS[1]), '--artifact-dir', '.', '--config', str(config), '--dry-run'), 'Installer:')):
            for prefix in ('', ':', '.:', '::./:'):
                with self.subTest(command=command[1:], prefix=prefix):
                    result, planted = self.run_planted(*command, path_prefix=prefix)
                    self.assertEqual(planted, '')
                    self.assertIn(expected, result.stderr)

    def test_shell_startup_files_do_not_reach_child_shells(self):
        config = ROOT / 'installer/example.json'
        for command in (('sh', str(ROOT / self.SCRIPTS[0]), '--yes'),
                        ('bash', str(ROOT / self.SCRIPTS[1]), '--artifact-dir', '.', '--config', str(config), '--dry-run', '--version', 'other'),
                        *(('bash', str(ROOT / name), '--engines', 'redis') for name in self.SCRIPTS[2:])):
            with self.subTest(command=command[1]), tempfile.TemporaryDirectory() as temporary:
                directory = Path(temporary); ran, reached = directory / 'ran', directory / 'reached'
                # Trusted programs that are themselves bash scripts, so that every root script starts a child shell.
                (directory / 'bin').mkdir()
                for name in ('python3', 'id'):
                    (directory / 'bin' / name).write_text(f'#!/bin/bash\ntouch "{reached}"\nexit 1\n'); (directory / 'bin' / name).chmod(0o755)
                (directory / 'startup').write_text(f'echo "$0" >> "{ran}"\n')
                env = dict(os.environ, PATH=str(directory / 'bin') + ':' + os.environ['PATH'], BASH_ENV=str(directory / 'startup'), ENV=str(directory / 'startup'))
                result = subprocess.run(command, cwd=directory, env=env, capture_output=True, text=True, stdin=subprocess.DEVNULL, start_new_session=True, timeout=30)
                self.assertTrue(reached.exists(), result.stderr)
                # Bash reads it for the script itself before any line of it runs; sudo removes the variable.
                self.assertEqual(ran.read_text().split() if ran.exists() else [], [command[1]] if command[0] == 'bash' else [])

    def test_the_planted_files_would_run_without_isolation(self):
        self.assertIn('json', self.run_planted(sys.executable, '-c', 'import json')[1])
        self.assertIn('uname', self.run_planted('sh', '-c', 'uname', path_prefix=':')[1])

    def test_every_python_call_of_the_root_scripts_is_isolated(self):
        import re
        for name in self.SCRIPTS:
            calls = [line.strip() for line in (ROOT / name).read_text().splitlines()
                     if re.search(r"(?:^|[ $('\"])python3['\"]?(?:,)? ['\"$/-]", line) and 'sudo python3' not in line and 'command -v' not in line]
            self.assertGreater(len(calls), 3)
            for line in calls:
                with self.subTest(script=name, line=line):
                    self.assertRegex(line, r"python3 -I (-|-c) |python3 -E -s |'python3', '-E', '-s'")


if __name__ == '__main__':
    unittest.main()
