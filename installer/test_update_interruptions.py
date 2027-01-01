"""Updates that are stopped or killed, run through installer.sh with the real update code.

Real: installer.sh, its signals and terminal, updates.py, file swaps. Stand-ins: the download,
systemctl, kubectl and Helm, which share one state file.
"""
import concurrent.futures
import contextlib
import fcntl
import hashlib
import io
import json
import os
from pathlib import Path
import pty
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile
import termios
import time
import unittest

ROOT = Path(__file__).resolve().parents[1]
VERSION = '0.1.0-alpha.106'
KIT = 'hakopod_' + VERSION + '_installer'
OLD_PG, NEW_PG = 'postgres:1@sha256:old', 'postgres:2@sha256:new'
LIVE = {'maxconn': '2000', 'frontend-config-snippet': 'traffic rules'}

# systemctl, kubectl and helm. AT names a command; KILL ends its caller there, and SLOW makes it take a while.
PROGRAM = r'''
import fcntl, hashlib, json, os, signal, sys, time
from pathlib import Path
root, name, args = Path(ROOT), Path(sys.argv[0]).name, sys.argv[1:]
if name == 'kubectl': args = [a for a in args if not a.startswith('--request-timeout')]
text = ' '.join([name, *args])
def load(): return json.loads((root / 'state.json').read_text())
def save(**changes):
    value = {**load(), **changes}
    (root / 'state.tmp').write_text(json.dumps(value)); (root / 'state.tmp').replace(root / 'state.json')
def log(line):
    with (root / 'log').open('a') as out: out.write(line + '\n')
def sha(path): return hashlib.sha256(path.read_bytes()).hexdigest()
def helper():
    files = sorted([*(root / 'maintenance').glob('*.py'), root / 'maintenance/pins.json'])
    return hashlib.sha256(''.join(p.name + sha(p) for p in files).encode()).hexdigest()
def pause(stage):
    """stage is `before`, `during` or `after` the effect of the command."""
    if os.environ.get('AT') and os.environ['AT'] in text and stage == os.environ.get('STAGE', 'during') and not (root / 'paused').exists():
        (root / 'paused').touch(); log('AT ' + text)
        if 'KILL' in os.environ:
            os.kill(os.getppid(), signal.SIGKILL)
            if os.environ['KILL'] == 'both': os.kill(os.getpid(), signal.SIGKILL)
        time.sleep(float(os.environ.get('SLOW', 0)))
def fail(why): log('FAILED ' + text + ': ' + why); sys.exit(why)
log(text); pause('before'); s = load()
if name == 'systemctl':
    unit = args[-1]
    if args[0] == 'stop': save(running={**s['running'], unit: ''})
    if args[0] in ('start', 'restart') and not (args[0] == 'start' and s['running'].get(unit)):
        pause('during')
        now = {'hakopod-dashboard': lambda: sha(root / 'tools/node/bin/node'), 'hakopod-maintenance': helper,
               'hakopod-k3s': lambda: 'v2+k3s1' if 'v2' in (root / 'tools/k3s').read_text() else 'v1+k3s1', 'hakopod-api': lambda: 'yes'}[unit]()
        if os.environ.get('BROKEN') == unit and (now == 'v2+k3s1' or unit == 'hakopod-dashboard' and 'v2' in (root / 'tools/node/bin/node').read_text()): fail('broken on purpose')
        save(running={**load()['running'], unit: now})
elif name == 'kubectl':
    if 'create' in args: print(Path(args[args.index('-f') + 1]).read_text()); sys.exit()
    if not s['running']['hakopod-k3s']: fail('connection refused')
    if '/readyz' in args: print('ok')
    elif 'node' in args: print(json.dumps({'status': {'conditions': [{'type': 'Ready', 'status': 'True'}], 'nodeInfo': {'kubeletVersion': s['running']['hakopod-k3s']}}}))
    elif 'replicasets' in args: print(json.dumps({'items': [{'metadata': {'annotations': {'deployment.kubernetes.io/revision': str(n)}, 'ownerReferences': [{'kind': 'Deployment', 'name': 'postgres'}]},
        'spec': {'template': {'spec': {'containers': [{'name': 'postgres', 'image': image}]}}}} for n, image in enumerate(s['replicasets'])]}))
    elif 'patch' in args: save(config=next(item['value'] for item in json.loads(Path(args[args.index('--patch-file') + 1]).read_text()) if item['path'] == '/data'))
    elif 'configmap' in args: print(json.dumps({'metadata': {'resourceVersion': '7', 'managedFields': s['fields']}, 'data': s['config']}))
    elif 'set' in args:
        image = args[-2].split('=', 1)[1]; save(postgres=image, ready=False, replicasets=[*s['replicasets'], image])
    elif 'rollout' in args:
        pause('during')
        if 'postgres' in text:
            if os.environ.get('BROKEN') == 'postgres' and 'new' in load()['postgres']: fail('timed out')
            save(ready=True)
    elif 'deployment' in args:
        part, image = ('postgres', s['postgres']) if 'postgres' in args else ('kubernetes-ingress-controller', s['haproxy'])
        print(json.dumps({'spec': {'replicas': 1, 'template': {'spec': {'containers': [{'name': part, 'image': image}]}}}}))
elif name == 'helm':
    history = s['helm']; verb = next(a for a in args if a in ('list', 'history', 'get', 'template', 'upgrade', 'rollback'))
    if verb == 'list':
        if history[-1]['status'].startswith('pending') and '--all' not in args: print('[]')
        else: print(json.dumps([{'name': 'hakopod-ingress', 'status': history[-1]['status']}]))
    elif verb == 'history': print(json.dumps(history))
    elif verb == 'get': print('{}')
    elif verb == 'template': print(json.dumps({'kind': 'Deployment', 'metadata': {'name': 'hakopod-ingress-kubernetes-ingress'}, 'spec': {'template': {'spec': {'containers': [{'name': 'kubernetes-ingress-controller', 'image': 'haproxy:new'}]}}}}))
    else:
        if verb == 'upgrade' and history[-1]['status'].startswith('pending'): fail('another operation (install/upgrade/rollback) is in progress')
        target = 'haproxy:new' if verb == 'upgrade' else next(h['image'] for h in history if h['revision'] == int(args[args.index('rollback') + 2]))
        entry = {'revision': len(history) + 1, 'image': target, 'status': 'pending-' + verb}
        save(helm=[*history, entry], haproxy=target, config={'maxconn': '1024'} if verb == 'rollback' else {**s['config'], 'nbthread': '4'})
        pause('during')
        done = [{**h, 'status': 'superseded' if h['status'] == 'deployed' else 'failed' if h['status'].startswith('pending') else h['status']} for h in history]
        save(helm=[*done, {**entry, 'status': 'deployed'}])
pause('after')
'''

# Loaded before the real maintenance.py: paths, and what needs a real server.
PRELUDE = r'''
import os, runpy, shutil, signal, sys, time, types
from pathlib import Path
import json
root, script = Path(ROOT), sys.argv[1]
sys.argv = sys.argv[1:]; sys.path.insert(0, str(Path(script).parent)); sys.dont_write_bytecode = True
import host, locks, maintenance, modules, updates as u
class Proxy:
    def __init__(self, module, **changes): self.__dict__.update(changes, _module=module)
    def __getattr__(self, name): return getattr(self._module, name)
locks.os = Proxy(os, geteuid=os.geteuid); locks.OWNER_UID = os.getuid()
locks.INSTALL_LOCK = maintenance.INSTALL_LOCK = root / 'run/install.lock'; locks.LEGACY_LOCK = root / 'legacy.lock'
locks.HELPER = maintenance.HELPER = root / 'maintenance'
os.geteuid = lambda: 0
u.TOOLS, u.UNITS, u.K3S_DATA = root / 'tools', root / 'units', root / 'k3s'
maintenance.STATE, maintenance.DOWNLOADS = root / 'state', root / 'downloads'
maintenance.CONFIG, maintenance.MARKER = root / 'config.json', root / 'marker.json'
maintenance.current = lambda: VERSION
modules.INGRESS_COPY = root / 'state/haproxy-settings.json'
modules.KUBE[:] = [str(root / 'bin/kubectl')]; modules.HELM[:] = [str(root / 'bin/helm')]
state = lambda: json.loads((root / 'state.json').read_text())
def up(unit): return lambda *_: bool(state()['running'][unit]) or (_ for _ in ()).throw(ConnectionRefusedError('refused'))
maintenance.dashboard_health, maintenance.api_health = up('hakopod-dashboard'), up('hakopod-api')
maintenance.backup = lambda *_: None
u.running_node = lambda: state()['running']['hakopod-dashboard']
u.helper_health = lambda: {'helper_sha256': state()['running']['hakopod-maintenance']}
u.free_space = lambda *_: None
host.architecture = lambda *_: 'arm64'
u.os = Proxy(os, getloadavg=lambda: (0, 0, 0), cpu_count=lambda: 4)
u.time = Proxy(time, sleep=lambda _: time.sleep(0.1))
wait_for = u.wait_for; u.wait_for = lambda what, check, seconds: wait_for(what, check, min(seconds, 3))
def download(url, digest, destination, limit=0): shutil.copyfile(root / 'remote' / url.rsplit('/', 1)[-1], destination)
u.download = download
run, exchange, swaps = u.run, u.exchange, []
u.run = lambda *args, **kw: run(*[sys.executable if str(a) == '/usr/bin/python3' else a for a in args], **kw)
def counted(*paths):
    exchange(*paths); swaps.append(paths)
    if os.environ.get('KILL_AFTER_SWAP') == str(len(swaps)): os.kill(os.getpid(), signal.SIGKILL)
u.exchange = counted
sys.modules['updates'] = u
runpy.run_path(script, run_name='__main__')
'''

# The network and platform of the bootstrap inside installer.sh.
BOOTSTRAP = r'''
import io, os, platform, sys, urllib.request
from pathlib import Path
platform.system, platform.machine, os.geteuid = (lambda: 'Linux'), (lambda: 'aarch64'), (lambda: 0)
class Opener:
    def open(self, request, timeout):
        answer = io.BytesIO((Path(ROOT) / 'assets' / request.full_url.rsplit('/', 1)[-1]).read_bytes()); answer.headers = {}
        return answer
urllib.request.build_opener = lambda *_: Opener()
exec(compile(sys.stdin.read().replace("Path('/opt/hakopod/current')", "Path(ROOT) / 'current'"), 'bootstrap', 'exec'))
'''


def sha(data): return hashlib.sha256(data).hexdigest()


def tool(text): return '#!/bin/sh\necho ' + text + '\n'


def archive(path, files):
    with tarfile.open(path, 'w:gz') as tar:
        for name, data in files.items():
            info = tarfile.TarInfo(name); info.size, info.mode = len(data), 0o755
            tar.addfile(info, io.BytesIO(data))
    return sha(path.read_bytes())


class Server:
    """A simulated installation that runs alpha.105's parts, and the release kit for it."""
    def __init__(self, root, kit=None, shell='sh'):
        self.root, self.shell = root, shell
        for name in ('tools/node/bin', 'units', 'maintenance', 'downloads', 'remote', 'assets', 'bin', 'k3s/server/db', 'k3s/agent/etc', 'releases', 'tmp', 'state'): (root / name).mkdir(parents=True)
        (root / 'current').symlink_to('releases/' + VERSION)
        for name in ('node/bin/node', 'helm', 'k3s'):
            (root / 'tools' / name).write_text(tool('k3s v1+k3s1' if name == 'k3s' else 'v1')); (root / 'tools' / name).chmod(0o755)
        (root / 'maintenance/maintenance.py').write_text('old helper'); (root / 'maintenance/pins.json').write_text(json.dumps({name: {'arm64': {'sha256': 'old'}} for name in ('node', 'helm')}))
        (root / 'units/hakopod-maintenance.service').write_text('old unit'); (root / 'k3s/server/db/state.db').write_text('datastore')
        (root / 'config.json').write_text(json.dumps({'node_name': 'server', 'database_mode': 'managed', 'deployment_mode': 'self-hosted'}))
        (root / 'marker.json').write_text('{"completed": true}')
        (root / 'remote/k3s').write_text(tool('k3s v2+k3s1'))
        pins = {'k3s': {'version': 'v2+k3s1', 'arm64': {'url': 'k3s', 'sha256': sha((root / 'remote/k3s').read_bytes())}, 'also_accepted': [{'version': 'v1+k3s1', 'arm64': sha((root / 'tools/k3s').read_bytes())}]},
                'postgres': NEW_PG, 'postgres_also_accepted': [OLD_PG]}
        for name, member in (('node', 'node-v2-linux-arm64/bin/node'), ('helm', 'linux-arm64/helm')):
            file = name + '-v2-linux-arm64.tar.gz'
            pins[name] = {'version': 'v2', 'arm64': {'url': 'https://example.test/' + file, 'sha256': archive(root / 'remote' / file, {member: tool('v2').encode()})}}
        files = {'installer/' + path.name: path.read_bytes() for path in (ROOT / 'installer').glob('*.py') if not path.name.startswith('test_')}
        files.update({'installer/pins.json': json.dumps(pins).encode(), 'installer/hakopod-maintenance.service': b'new unit', 'scripts/install.sh': b'', 'deploy/charts/hakopod-platform/values.yaml': b'',
                      **{'deploy/' + name + '/README': b'' for name in ('storage', 'cert-manager', 'database-controllers')}, 'deploy/cert-manager/values.yaml': b''}, **(kit or {}))
        archive(root / 'assets' / (KIT + '.tar.gz'), {KIT + '/' + name: data for name, data in files.items()})
        (root / 'assets/upgrade.json').write_text('{}')
        (root / 'assets/SHA256SUMS').write_text(''.join(sha(path.read_bytes()) + '  ' + path.name + '\n' for path in sorted((root / 'assets').iterdir())))
        code = {'program.py': PROGRAM, 'prelude.py': PRELUDE, 'bootstrap.py': BOOTSTRAP}
        for name, text in code.items(): (root / name).write_text('ROOT = ' + repr(str(root)) + '\nVERSION = ' + repr(VERSION) + '\n' + text)
        for name in ('systemctl', 'kubectl', 'helm'): self.program(name, f'exec "{sys.executable}" -I -S -c \'import sys; sys.argv[0] = "{name}"; exec(open("{root}/program.py").read())\' "$@"')
        last = '"$@"' if kit else f'"{root}/prelude.py" "$@"'
        self.program('python3', f'if [ "$1 $2" = "-I -" ]; then shift 2; exec "{sys.executable}" -I -c \'exec(open("{root}/bootstrap.py").read())\' "$@"; fi\n'
                     f'case "$3" in */maintenance.py) shift 2; exec "{sys.executable}" -E -s {last};; esac\nexec "{sys.executable}" "$@"')
        self.start()

    def program(self, name, text):
        (self.root / 'bin' / name).write_text('#!/bin/sh\n' + text + '\n'); (self.root / 'bin' / name).chmod(0o755)

    def start(self):
        self.save({'running': {'hakopod-dashboard': self.digest('tools/node/bin/node'), 'hakopod-maintenance': 'old helper', 'hakopod-k3s': 'v1+k3s1', 'hakopod-api': 'yes'},
                   'postgres': OLD_PG, 'ready': True, 'replicasets': [OLD_PG], 'haproxy': 'haproxy:old', 'config': LIVE, 'fields': [],
                   'helm': [{'revision': 1, 'image': 'haproxy:old', 'status': 'deployed'}]})

    def save(self, value): (self.root / 'state.json').write_text(json.dumps(value))
    def state(self): return json.loads((self.root / 'state.json').read_text())
    def digest(self, name): return sha((self.root / name).read_bytes())
    def log(self): return (self.root / 'log').read_text() if (self.root / 'log').exists() else ''

    def run(self, *arguments, interrupt=None, **env):
        """Run installer.sh in its own terminal. interrupt(terminal) is called at the command named AT."""
        for name in ('log', 'paused'): (self.root / name).unlink(missing_ok=True)
        master, slave = pty.openpty()
        environment = dict(os.environ, PATH=str(self.root / 'bin') + ':' + os.environ['PATH'], TMPDIR=str(self.root / 'tmp'), **{name: str(value) for name, value in env.items()})
        modes = termios.tcgetattr(slave); modes[3] |= termios.NOFLSH; termios.tcsetattr(slave, termios.TCSANOW, modes)  # keep the output to check
        def terminal(): os.setsid(); fcntl.ioctl(0, termios.TIOCSCTTY, 0)
        process = subprocess.Popen([self.shell, str(ROOT / 'scripts/installer.sh'), *arguments], stdin=slave, stdout=slave, stderr=slave, env=environment, preexec_fn=terminal)
        os.close(slave); os.set_blocking(master, False)
        output, deadline, closed = b'', time.monotonic() + 60, False
        def collect():
            nonlocal output
            with contextlib.suppress(OSError):
                while data := os.read(master, 65536): output += data
        while process.poll() is None:
            if not closed: collect()
            if time.monotonic() > deadline: process.kill(); raise AssertionError('timed out: ' + output.decode() + self.log())
            if interrupt and ('\nAT ' in self.log() or env.get('AT') is None and b'STARTED' in output):
                interrupt(master, process); closed = interrupt is hang_up; interrupt = None
            time.sleep(0.02)
        if not closed: collect(); os.close(master)
        return process.returncode, output.decode().replace('\r\n', '\n')

    def settled(self):
        """Wait for a command that outlived its killed caller."""
        lock = self.root / 'run/install.lock'
        with lock.open('a') as stream: fcntl.flock(stream, fcntl.LOCK_EX)


def control_c(terminal, process):
    for _ in range(3): os.write(terminal, b'\x03'); time.sleep(0.05)


def hang_up(terminal, process):
    os.killpg(process.pid, signal.SIGHUP)  # as the login shell does
    os.close(terminal)


class InterruptionTests(unittest.TestCase):
    maxDiff = None

    def each(self, cases, check):
        def one(case):
            with tempfile.TemporaryDirectory(prefix='hkfix-') as directory: check(Path(directory).resolve(), *case)
        with concurrent.futures.ThreadPoolExecutor(4) as pool:
            for case, future in [(case, pool.submit(one, case)) for case in cases]:
                with self.subTest(case=case): future.result()

    def old(self, server):
        s = server.state()
        self.assertEqual({**s['running'], 'hakopod-maintenance': ''}, {'hakopod-dashboard': sha(tool('v1').encode()), 'hakopod-maintenance': '', 'hakopod-k3s': 'v1+k3s1', 'hakopod-api': 'yes'})
        self.assertEqual((s['postgres'], s['ready'], s['haproxy'], s['helm'][-1]['status'], s['config']), (OLD_PG, True, 'haproxy:old', 'deployed', LIVE))
        self.leftovers(server)

    def leftovers(self, server):
        self.assertEqual([str(path) for path in server.root.rglob('*.new')] + [str(path) for path in (server.root / 'tools').glob('.update-*')] + list((server.root / 'state').glob('*.partial')) + list((server.root / 'tmp').iterdir()), [])

    def updated_runtime(self, server):
        s = server.state()['running']
        self.assertEqual(s['hakopod-dashboard'], sha(tool('v2').encode())); self.assertEqual(server.digest('tools/node/bin/node'), s['hakopod-dashboard'])
        self.assertEqual((server.root / 'tools/helm').read_text(), tool('v2'))
        self.assertTrue((server.root / 'maintenance/stops.py').is_file()); self.assertEqual((server.root / 'units/hakopod-maintenance.service').read_text(), 'new unit')
        import maintenance
        self.assertEqual(s['hakopod-maintenance'], maintenance.helper_digest(server.root / 'maintenance'))
        self.assertEqual((server.root / 'tools/node.previous/bin/node').read_text(), tool('v1'))
        self.assertEqual((server.root / 'tools/helm.previous').read_text(), tool('v1'))
        self.assertEqual((server.root / 'maintenance.previous/maintenance.py').read_text(), 'old helper')

    def with_runtime(self, root, **kw):
        """The other components only ask for the pins of the new helper."""
        server = Server(root, **kw)
        with tarfile.open(root / 'assets' / (KIT + '.tar.gz')) as kit: (root / 'maintenance/pins.json').write_bytes(kit.extractfile(KIT + '/installer/pins.json').read())
        return server

    def test_ctrl_c_three_times_puts_the_old_version_back(self):
        shells = ['sh'] + [shell for shell in ('/bin/dash', '/bin/bash') if Path(shell).exists()]
        def check(root, component, at, interrupt, shell):
            server = Server(root, shell=shell) if component == 'runtime' else self.with_runtime(root, shell=shell)
            code, output = server.run('--update', component, '--yes', interrupt=interrupt, AT=at, SLOW=0.8, STAGE='during' if 'start' in at else 'after')
            self.old(server)
            self.assertNotEqual(code, 0)
            if interrupt is control_c:
                for text in ('Stop requested', 'Still working', 'Putting the previous version back', 'The previous version is back in use'): self.assertIn(text, output)
                self.assertNotIn('Traceback', output)
            code, output = server.run('--update', component, '--yes')
            self.assertEqual(code, 0, output); self.assertIn('up to date' if component != 'k3s' else 'is running', output)
        points = (('runtime', 'restart hakopod-dashboard'), ('runtime', 'restart hakopod-maintenance'), ('k3s', 'start hakopod-k3s'), ('k3s', 'stop hakopod-k3s'), ('database', 'set image'))
        self.each([(*point, control_c, shells[number % len(shells)]) for number, point in enumerate(points)]
                  + [(*point, hang_up, 'sh') for point in points], check)

    def test_ctrl_c_lets_helm_finish(self):
        def check(root, interrupt):
            server = self.with_runtime(root)
            code, output = server.run('--update', 'ingress', '--yes', interrupt=interrupt, AT='helm upgrade', SLOW=0.8)
            s = server.state()
            self.assertEqual((s['haproxy'], s['helm'][-1]['status'], s['config']), ('haproxy:new', 'deployed', LIVE), output)
            self.leftovers(server)
            if interrupt is control_c: self.assertEqual((code, 'HAProxy is up to date' in output), (0, True), output)
        self.each([(control_c,), (hang_up,)], check)

    def test_ctrl_c_before_a_change_changes_nothing(self):
        def check(root):
            server = self.with_runtime(root); before = server.state()
            code, output = server.run('--update', 'ingress', '--yes', interrupt=control_c, AT='helm template', SLOW=0.5, STAGE='after')
            self.assertEqual(code, 1); self.assertIn('The installed versions did not change', output); self.assertEqual(server.state(), before)
        self.each([()], check)

    def test_a_killed_runtime_update_is_finished_by_the_next_run(self):
        def check(root, env):
            server = Server(root)
            code, output = server.run('--update', 'runtime', '--yes', **env)
            self.assertEqual(code, 128 + signal.SIGKILL, server.log()); self.assertIn('Run the same command again', output); server.settled()
            code, output = server.run('--update', 'runtime', '--yes')
            self.assertEqual(code, 0, output); self.assertIn('up to date', output)
            self.updated_runtime(server); self.leftovers(server)
            self.assertIn('already up to date', server.run('--update', 'runtime', '--yes')[1])
        self.each([({'KILL_AFTER_SWAP': n},) for n in (1, 2, 3)] + [({'KILL': 1, 'AT': at, 'STAGE': stage},) for at, stage in (
            ('restart hakopod-dashboard', 'before'), ('restart hakopod-dashboard', 'after'), ('daemon-reload', 'after'), ('restart hakopod-maintenance', 'after'))], check)

    def test_a_killed_k3s_update_is_finished_by_the_next_run(self):
        def check(root, env):
            server = self.with_runtime(root)
            server.run('--update', 'k3s', '--yes', **env); server.settled()
            code, output = server.run('--update', 'k3s', '--yes')
            self.assertEqual(code, 0, output)
            s = server.state()['running']; self.assertEqual((s['hakopod-k3s'], s['hakopod-api']), ('v2+k3s1', 'yes'))
            self.assertEqual((server.root / 'tools/k3s.previous').read_text(), tool('k3s v1+k3s1')); self.leftovers(server)
            self.assertEqual(server.run('--update', 'k3s', '--yes')[0], 0); self.assertNotIn('stop hakopod-k3s', server.log())
        self.each([({'KILL_AFTER_SWAP': 1},)] + [({'KILL': 1, 'AT': at, 'STAGE': stage},) for at, stage in (
            ('stop hakopod-k3s', 'after'), ('start hakopod-k3s', 'before'), ('start hakopod-k3s', 'after'))], check)

    def test_a_killed_update_to_a_broken_version_returns_to_the_old_one(self):
        def check(root, component, broken, env):
            server = Server(root) if component == 'runtime' else self.with_runtime(root)
            server.run('--update', component, '--yes', BROKEN=broken, **env); server.settled()
            code, output = server.run('--update', component, '--yes', BROKEN=broken)
            self.assertEqual(code, 1, output); self.assertIn('The previous version is back in use', output)
            self.old(server)
        self.each([('runtime', 'hakopod-dashboard', {'KILL_AFTER_SWAP': 1}), ('k3s', 'hakopod-k3s', {'KILL_AFTER_SWAP': 1}),
                   ('database', 'postgres', {'KILL': 1, 'AT': 'set image', 'STAGE': 'after'})], check)

    def test_a_killed_database_update_is_finished_by_the_next_run(self):
        def check(root, at):
            server = self.with_runtime(root)
            server.run('--update', 'database', '--yes', KILL=1, AT=at, STAGE='after'); server.settled()
            code, output = server.run('--update', 'database', '--yes')
            self.assertEqual(code, 0, output)
            s = server.state(); self.assertEqual((s['postgres'], s['ready'], s['running']['hakopod-api']), (NEW_PG, True, 'yes'))
        self.each([('stop hakopod-api',), ('set image',), ('start hakopod-api',)], check)

    def test_a_killed_helm_change_is_undone_and_repeated(self):
        def check(root, kill, at):
            server = self.with_runtime(root)
            code, output = server.run('--update', 'ingress', '--yes', KILL=kill, AT=at, SLOW=5 if kill == 1 else 0.5)
            if kill == 1:  # Helm outlives the update, and still holds the lock.
                code, output = server.run('--update', 'ingress', '--yes')
                self.assertEqual(code, 1); self.assertIn('Another installer', output); server.settled()
            else: self.assertEqual(server.state()['helm'][-1]['status'], 'pending-upgrade')
            code, output = server.run('--update', 'ingress', '--yes')
            self.assertEqual(code, 0, output)
            if kill == 'both': self.assertIn('did not finish (Helm status: pending-upgrade)', output)
            s = server.state()
            self.assertEqual((s['haproxy'], s['helm'][-1]['status'], s['config']), ('haproxy:new', 'deployed', LIVE))
            for path in (root / 'tmp').iterdir(): shutil.rmtree(path)  # a kill leaves the temporary files
            self.leftovers(server)
        self.each([('both', 'helm upgrade'), (1, 'helm upgrade')], check)

    def test_the_bootstrap_waits_for_the_helper(self):
        helper = b"""import signal, sys, time
'--check-upgrade'
if '--check-upgrade' in sys.argv: sys.exit(0)
asked = []
for number in (signal.SIGINT, signal.SIGHUP): signal.signal(number, lambda *_: asked.append(1))
print('STARTED', flush=True)
while len(asked) < 3: time.sleep(0.02)
time.sleep(0.5); print('UNDONE', flush=True); sys.exit(7)
"""
        def check(root, arguments, shell):
            server = Server(root, kit={'installer/maintenance.py': helper}, shell=shell)
            code, output = server.run(*arguments, interrupt=control_c)
            self.assertEqual((code, 'UNDONE' in output), (7, True), output); self.leftovers(server)
        self.each([(arguments, shell) for arguments in (('--update', 'runtime', '--yes'), ('--upgrade', '--yes', '--version', VERSION))
                   for shell in ('sh', '/bin/dash', '/bin/bash') if shell == 'sh' or Path(shell).exists()], check)


if __name__ == '__main__': unittest.main()
