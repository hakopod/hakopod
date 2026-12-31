#!/usr/bin/env python3
"""Update what an installation runs on, from the verified kit of the installed release.

`runtime` replaces Node, Helm and the maintenance helper and follows every
command-line upgrade. K3s, HAProxy, cert-manager and PostgreSQL are separate,
because each briefly interrupts something. Every update downloads and checks
first, then changes one thing, checks it again and puts the old one back if
that fails. No update restarts an application itself.
"""
import contextlib
import ctypes
import errno
import http.client
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.parse
import urllib.request

import host
import locks
import maintenance
import modules

KIT = Path(__file__).resolve().parents[1]
TOOLS = Path('/opt/hakopod/tools')
UNITS = Path('/etc/systemd/system')
K3S_DATA = Path('/var/lib/hakopod/k3s')
SOURCES = ('https://nodejs.org/dist/', 'https://get.helm.sh/', 'https://github.com/k3s-io/k3s/releases/download/')
KUBE = modules.KUBE
HELM = modules.HELM
SYSTEM = ['-n', 'hakopod-system']
COMMAND = 'sudo sh installer.sh --update '
PLANS = {
    'runtime': 'Update Node, Helm and the maintenance helper. The dashboard restarts, so it is away for some seconds. '
               'The API, K3s and your applications keep running.',
    'k3s': 'Update K3s on this server. Kubernetes and the parts of Hakopod that use it do not answer for about a minute. '
           'Running applications keep serving; nothing new starts until K3s is back. On a slow or busy server public traffic can '
           'stop until then, and Kubernetes can restart applications that do not answer it in time. Choose a quiet moment.',
    'ingress': 'Update HAProxy. Public HTTP, HTTPS and TCP traffic to your applications stops for up to about a minute while its pod is replaced, '
               'and open connections close. The applications are not restarted.',
    'cert-manager': 'Update cert-manager. Certificates in use stay valid; new ones wait until it is back.',
    'database': 'Update the PostgreSQL pod that stores Hakopod\'s own data. The API and dashboard do not work for up to a minute. '
                'Your applications and their databases are not touched.',
}


class Interrupted(KeyboardInterrupt):
    """A closed terminal or a stop request."""


STOPS = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)


class NotUndone(ValueError):
    """A failed update that could not be put back completely."""


def pins():
    return json.loads((KIT / 'installer/pins.json').read_text())


def run(*args, timeout=240, **kwargs):
    """Run a command; its error output is part of the reason when it fails."""
    result = subprocess.run([str(item) for item in args], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, text=True, timeout=timeout, **kwargs)
    if result.returncode:
        lines = maintenance.redact_log(result.stderr.strip()[-600:]).splitlines()
        raise ValueError(Path(str(args[0])).name + ' failed' + (': ' + lines[-1].strip(' \t*') if lines else ''))
    return result.stdout


def read(*args):
    raw = run(*KUBE, *args, '-o', 'json', timeout=30)
    return json.loads(raw) if raw.strip() else {}


def wait_for(what, check, seconds):
    deadline = time.monotonic() + seconds
    while True:
        try:
            if check(): return
            reason = ''
        except (OSError, ValueError, KeyError, http.client.HTTPException, subprocess.SubprocessError) as error:
            reason = ' (' + str(error)[:300] + ')'
        if time.monotonic() > deadline: raise ValueError(what + ' did not become ready in time' + reason)
        time.sleep(2)


class HTTPSOnly(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if urllib.parse.urlsplit(newurl).scheme != 'https': raise ValueError('Downloads cannot redirect outside HTTPS')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def download(url, digest, destination, limit=256 << 20):
    """Fetch one pinned file. It gets its final name only after its checksum matches."""
    if not url.startswith(SOURCES): raise ValueError('Unexpected download address')
    partial = destination.with_name(destination.name + '.partial')
    partial.unlink(missing_ok=True)
    request = urllib.request.Request(url, headers={'User-Agent': 'hakopod-maintenance'})
    try:
        deadline, total = time.monotonic() + 600, 0
        with urllib.request.build_opener(HTTPSOnly()).open(request, timeout=30) as source, partial.open('xb') as target:
            while chunk := source.read(1 << 20):
                total += len(chunk)
                if total > limit or time.monotonic() > deadline: raise ValueError('Download exceeded its size or time limit')
                target.write(chunk)
        if host.digest(partial) != digest: raise ValueError('Download checksum mismatch: ' + destination.name)
        partial.chmod(0o600)
        partial.replace(destination)
    finally:
        partial.unlink(missing_ok=True)


def exchange(first, second):
    """Swap two paths in one step, so there is always a usable file or directory at both."""
    renameat2 = getattr(ctypes.CDLL(None, use_errno=True), 'renameat2', None)
    if renameat2 is not None:
        if renameat2(-100, os.fsencode(first), -100, os.fsencode(second), 2) == 0: return
        code = ctypes.get_errno()
        if code not in (errno.ENOSYS, errno.EINVAL): raise OSError(code, os.strerror(code), str(first))
    # Filesystems without an atomic exchange.
    aside = second.with_name(second.name + '.swap')
    first.rename(aside)
    second.rename(first)
    aside.rename(second)


def discard(path):
    if path.is_dir() and not path.is_symlink(): shutil.rmtree(path)
    else: path.unlink(missing_ok=True)


class Steps:
    """Changes in order; a failure undoes the finished ones, newest first, and removes the prepared files."""
    def __init__(self, *prepared):
        self.undo, self.prepared = [], prepared
        for path in prepared: discard(path)

    def replace(self, new, installed):
        exchange(new, installed)
        self.undo.append(lambda: exchange(new, installed))

    def write(self, path, text):
        previous = path.read_text()
        if previous == text: return
        host.write(path, text, 0o644)
        self.undo.append(lambda: host.write(path, previous, 0o644))

    def __enter__(self):
        return self

    def __exit__(self, kind, error, _):
        if kind is None: return False
        # Finish putting things back even if the terminal goes away.
        for number in STOPS: signal.signal(number, signal.SIG_IGN)
        failures = []
        for action in reversed(self.undo):
            try: action()
            except Exception as failure: failures.append(str(failure))
        reason = str(error).rstrip('.') if isinstance(error, (ValueError, OSError, Interrupted)) else kind.__name__
        if failures:
            raise NotUndone(reason + '. Putting the previous version back also failed: ' + '; '.join(failures)
                            + '. The previous files are kept beside the installed ones, ending in .new or .previous.') from error
        with contextlib.suppress(OSError):
            for path in self.prepared: discard(path)
        raise ValueError(reason + ('. The previous version is back in use.' if self.undo else '. Nothing was changed.')) from error


def free_space(need, *paths):
    for path in paths:
        if shutil.disk_usage(path).free < need: raise ValueError(f'{path} needs {need >> 30} GiB of free space for this update')


def helper_health():
    connection = http.client.HTTPConnection('localhost', timeout=5)
    connection.sock = socket.socket(socket.AF_UNIX)
    connection.sock.settimeout(5)
    try:
        connection.sock.connect(maintenance.SOCKET)
        connection.request('GET', '/health')
        response = connection.getresponse()
        return json.loads(response.read(65536)) if response.status == 200 else {}
    finally: connection.close()


def same_files(first, second):
    def listing(root): return {str(path.relative_to(root)): host.digest(path) for path in root.rglob('*')
                               if path.is_file() and '__pycache__' not in path.parts}
    return first.is_dir() and second.is_dir() and listing(first) == listing(second)


def certificate_unit(text):
    """Units of earlier releases cannot reach the directory of the installation lock."""
    if 'RuntimeDirectory=hakopod\n' in text: return text
    return text.replace('\nProtectSystem=strict\n', '\nProtectSystem=strict\n' + host.LOCK_DIRECTORY, 1)


def prepare_runtime(wanted, arch, node, helm, new_helper):
    """Download, check and start each new part beside the installed one."""
    with tempfile.TemporaryDirectory(prefix='.update-', dir=TOOLS) as temporary:
        stage = Path(temporary)
        for name in ('node', 'helm'):
            pin = wanted[name][arch]
            archive = maintenance.cached_tool(name, wanted, arch)
            if archive is None:
                archive = maintenance.DOWNLOADS / f'{name}-{wanted[name]["version"]}-{arch}.tar.gz'
                print('Downloading ' + name + ' ' + wanted[name]['version'], flush=True)
                download(pin['url'], pin['sha256'], archive)
            root = pin['url'].rsplit('/', 1)[1].removesuffix('.tar.gz') if name == 'node' else 'linux-' + arch
            host.unpack(archive, stage / name, root)
            (stage / name / root).rename(node) if name == 'node' else (stage / name / root / 'helm').rename(helm)
    helm.chmod(0o755)
    if run(node / 'bin/node', '--version', timeout=30).strip() != wanted['node']['version']: raise ValueError('The downloaded Node does not start')
    if not run(helm, 'version', '--short', timeout=30).startswith(wanted['helm']['version']): raise ValueError('The downloaded Helm does not start')
    maintenance.write_helper(new_helper)
    run('/usr/bin/python3', '-E', '-s', '-B', new_helper / 'maintenance.py', '--help', timeout=30)


def runtime(config):
    wanted, arch = pins(), host.architecture()
    if not maintenance.accepted_k3s(wanted, arch, TOOLS / 'k3s'):
        raise ValueError('This release does not know the installed K3s, so its helper could not upgrade this server. Nothing was changed')
    wait_for('The dashboard, which must work before the update,', lambda: maintenance.dashboard_health(config), 10)
    free_space(1 << 30, '/opt/hakopod', '/var/lib/hakopod')
    maintenance.DOWNLOADS.mkdir(mode=0o700, parents=True, exist_ok=True)
    helper = locks.HELPER
    node, helm, new_helper = TOOLS / 'node.new', TOOLS / 'helm.new', helper.with_name('maintenance.new')
    unit, certificate = UNITS / 'hakopod-maintenance.service', UNITS / 'hakopod-dashboard-certificate.service'
    def restart(name): run('systemctl', 'restart', name)
    def dashboard(): wait_for('The dashboard', lambda: maintenance.dashboard_health(config), 90)
    kept = []
    with Steps(node, helm, new_helper) as steps:
        prepare_runtime(wanted, arch, node, helm, new_helper)
        if host.digest(node / 'bin/node') != host.digest(TOOLS / 'node/bin/node'):
            # Undone in reverse: the old Node returns first, then the dashboard restarts with it.
            steps.undo.append(lambda: (restart('hakopod-dashboard'), dashboard()))
            steps.replace(node, TOOLS / 'node')
            kept.append(node)
            restart('hakopod-dashboard')
            dashboard()
        if host.digest(helm) != host.digest(TOOLS / 'helm'):
            steps.replace(helm, TOOLS / 'helm')
            kept.append(helm)
        service = (KIT / 'installer/hakopod-maintenance.service').read_text()
        if not same_files(new_helper, helper) or unit.read_text() != service:
            steps.undo.append(lambda: (run('systemctl', 'daemon-reload'), restart('hakopod-maintenance'),
                                       run('systemctl', 'is-active', 'hakopod-maintenance')))
            steps.write(unit, service)
            if certificate.is_file(): steps.write(certificate, certificate_unit(certificate.read_text()))
            steps.replace(new_helper, helper)
            kept.append(new_helper)
            run('systemctl', 'daemon-reload')
            restart('hakopod-maintenance')
            digest = host.digest(KIT / 'installer/pins.json')
            wait_for('The maintenance helper', lambda: helper_health().get('runtime_pins_sha256') == digest, 60)
    for path in (node, helm, new_helper):
        if path in kept:
            previous = path.with_suffix('.previous')
            discard(previous)
            path.rename(previous)
        else: discard(path)
    try: prune_downloads(wanted, arch)
    except (OSError, ValueError, KeyError) as error: print('Could not remove older downloads: ' + str(error))
    print(f'Node {wanted["node"]["version"]}, Helm {wanted["helm"]["version"]} and the maintenance helper are up to date.' if kept
          else 'Node, Helm and the maintenance helper are already up to date.')


def prune_downloads(wanted, arch):
    """Keep the downloads of the installed and the previous runtime."""
    keep = [wanted]
    previous = locks.HELPER.with_name('maintenance.previous') / 'pins.json'
    if previous.is_file(): keep.append(json.loads(previous.read_text()))
    for name in ('node', 'helm'):
        digests = {item[name][arch]['sha256'] for item in keep}
        for path in maintenance.DOWNLOADS.glob(name + '-*' + arch + '.tar.gz'):
            if host.digest(path) not in digests: path.unlink()


def require_runtime():
    if host.digest(maintenance.installed_pins()) != host.digest(KIT / 'installer/pins.json'):
        raise ValueError('Update the runtime first: ' + COMMAND + 'runtime')


def kubernetes_ready(node, version=None):
    if run(*KUBE, 'get', '--raw', '/readyz', timeout=30).strip() != 'ok': return False
    status = read('get', 'node', node)['status']
    ready = [item for item in status['conditions'] if item['type'] == 'Ready']
    return bool(ready) and ready[0]['status'] == 'True' and version in (None, status['nodeInfo']['kubeletVersion'])


def start_api():
    """The API ends without an error when it loses its database, and then systemd leaves it stopped."""
    run('systemctl', 'start', 'hakopod-api')
    wait_for('The API', maintenance.api_health, 90)


def k3s(config):
    require_runtime()
    wanted, arch = pins(), host.architecture()
    pin, version, node = wanted['k3s'][arch], wanted['k3s']['version'], config['node_name']
    binary, new = TOOLS / 'k3s', TOOLS / 'k3s.new'
    if host.digest(binary) == pin['sha256']: return print('K3s ' + version + ' is already installed.')
    if not maintenance.accepted_k3s(wanted, arch, binary): raise ValueError('The installed K3s is not one this release can update')
    load = os.getloadavg()[0]
    if load > 2 * os.cpu_count():
        # K3s takes over the running containers at its start and restarts those that do not answer within seconds.
        raise ValueError(f'The server is too busy to restart K3s safely (load {load:.0f} on {os.cpu_count()} processors). Nothing was changed; retry at a quieter moment')
    wait_for('K3s, which must work before the update,', lambda: kubernetes_ready(node), 10)
    installed = read('get', 'node', node)['status']['nodeInfo']['kubeletVersion']
    datastore = K3S_DATA / 'server/db'
    size = sum(path.stat().st_size for path in datastore.rglob('*') if path.is_file())
    free_space((1 << 30) + size, '/opt/hakopod', '/var/lib/hakopod')
    backup = maintenance.STATE / ('backup-k3s-' + time.strftime('%Y%m%d%H%M%S'))

    def start(expected):
        # The unit reports ready only after K3s does, and gives up after five minutes.
        subprocess.run(['systemctl', 'reset-failed', 'hakopod-k3s'], stderr=subprocess.DEVNULL, timeout=30)
        run('systemctl', 'start', 'hakopod-k3s', timeout=360)
        wait_for('K3s', lambda: kubernetes_ready(node, expected), 300)
        start_api()
    with Steps(new) as steps:
        print('Downloading K3s ' + version, flush=True)
        download(pin['url'], pin['sha256'], new)
        new.chmod(0o755)
        if version not in run(new, '--version', timeout=60): raise ValueError('The downloaded K3s does not start')
        host.prompt_node_reports(K3S_DATA / 'agent/etc/kubelet.conf.d')  # read at the start below
        print('Stopping K3s; applications keep serving', flush=True)
        steps.undo.append(lambda: start(installed))
        run('systemctl', 'stop', 'hakopod-k3s')
        shutil.copytree(datastore, backup)
        steps.replace(new, binary)
        steps.undo.append(lambda: run('systemctl', 'stop', 'hakopod-k3s'))
        start(version)
    new.replace(binary.with_name('k3s.previous'))
    print('K3s ' + version + ' is running. A copy of its datastore from before the update is in ' + str(backup) + '.')


def pull(image):
    """Fetch an image while the old one still serves, so the interruption stays short."""
    registry, separator, _ = image.partition('/')
    if not separator: image = 'docker.io/library/' + image
    elif '.' not in registry: image = 'docker.io/' + image
    run(TOOLS / 'k3s', 'crictl', '--config', K3S_DATA / 'agent/etc/crictl.yaml', 'pull', image, timeout=600)


def helm_release(name, namespace):
    raw = run(*HELM, '-n', namespace, 'list', '--filter', '^' + name + '$', '-o', 'json', timeout=60)
    return bool(json.loads(raw or '[]'))


def upgrade_chart(name, namespace, chart, values):
    print('Updating ' + name, flush=True)
    run(*HELM, 'upgrade', name, chart, '--namespace', namespace, '--values', values, '--atomic', '--wait', '--timeout', '4m', timeout=600)


def container_image(namespace, deployment, container):
    item = read('-n', namespace, 'get', 'deployment', deployment, '--ignore-not-found')
    return next((part['image'] for part in item['spec']['template']['spec']['containers'] if part['name'] == container), '') if item else ''


def chart_images(name, namespace, chart, values):
    """What a chart would run, as kind/name -> container -> image."""
    rendered = run(*HELM, 'template', name, chart, '--namespace', namespace, '--values', values, '--kube-version', pins()['k3s']['version'], timeout=60)
    with tempfile.NamedTemporaryFile('w', suffix='.yaml') as stream:
        stream.write(rendered)
        stream.flush()
        items = modules.documents(run(*KUBE, 'create', '--dry-run=client', '-f', stream.name, '-o', 'json', timeout=60))['items']
    return {item['metadata']['name']: {part['name']: part['image'] for part in item['spec']['template']['spec']['containers']}
            for item in items if item['kind'] == 'Deployment'}


def update_chart(label, name, namespace, chart, values):
    if not helm_release(name, namespace): raise ValueError(label + ' is not installed by Hakopod on this server')
    wanted = chart_images(name, namespace, chart, values)
    def current(): return {deployment: {part: container_image(namespace, deployment, part) for part in parts} for deployment, parts in wanted.items()}
    if current() == wanted: return print(label + ' is already up to date.')
    for image in sorted({image for parts in wanted.values() for image in parts.values()}): pull(image)
    try: upgrade_chart(name, namespace, chart, values)
    except ValueError as error: raise ValueError(str(error) + '. Helm put the previous version back; check it with: sudo /opt/hakopod/tools/helm --kubeconfig /etc/hakopod/admin-kubeconfig -n ' + namespace + ' history ' + name) from None
    if current() != wanted: raise ValueError(label + ' does not run the expected version')
    print(label + ' is up to date.')


def ingress(config):
    require_runtime()
    with tempfile.TemporaryDirectory(prefix='hakopod-update-') as temporary:
        values = Path(temporary) / 'haproxy.json'
        merged, live = modules.ingress_values(read, lambda command, **_: run(*command, timeout=30))
        values.write_text(json.dumps(merged))
        try: update_chart('HAProxy', 'hakopod-ingress', 'haproxy-controller', KIT / 'deploy/charts/hakopod-platform', values)
        finally: modules.keep_ingress_config(live, read, run)


def cert_manager(config):
    require_runtime()
    folder = KIT / 'deploy/cert-manager'
    digest, name = (folder / 'checksums.sha256').read_text().split()
    if host.digest(folder / name) != digest: raise ValueError('The cert-manager chart does not match its checksum')
    update_chart('cert-manager', 'hakopod-cert-manager', 'cert-manager', folder / name, folder / 'values.yaml')


def database(config):
    require_runtime()
    if config.get('database_mode', 'managed') != 'managed': raise ValueError('This installation uses its own PostgreSQL server; update that one yourself')
    image, installed = pins()['postgres'], container_image('hakopod-system', 'postgres', 'postgres')
    if installed == image: return print('PostgreSQL is already up to date.')
    if installed not in pins()['postgres_also_accepted']: raise ValueError('The installed PostgreSQL image is not one this release can update')
    pull(image)
    backup = maintenance.STATE / ('backup-' + str(time.time_ns()))
    backup.mkdir(mode=0o700, parents=True)
    maintenance.backup(config, backup)

    def switch(value):
        run('systemctl', 'stop', 'hakopod-api')
        try:
            run(*KUBE, *SYSTEM, 'set', 'image', 'deployment/postgres', 'postgres=' + value, '--field-manager=hakopod-installer')
            run(*[item for item in KUBE if not item.startswith('--request-timeout')], *SYSTEM, 'rollout', 'status', 'deployment/postgres', '--timeout=180s')
        finally: start_api()
    with Steps() as steps:
        steps.undo.append(lambda: switch(installed))
        switch(image)
    print('PostgreSQL is up to date. A backup from before the update is in ' + str(backup) + '.')


UPDATES = {'runtime': runtime, 'k3s': k3s, 'ingress': ingress, 'cert-manager': cert_manager, 'database': database}


def print_remaining(config):
    try: remaining(config)
    except (ValueError, KeyError, OSError, subprocess.SubprocessError) as error:
        print('Could not check for newer versions of the other components: ' + str(error)[:300])


def remaining(config):
    """Name the newer components this release brings, with the command for each."""
    wanted, commands = pins(), []
    if host.digest(TOOLS / 'k3s') != wanted['k3s'][host.architecture()]['sha256']: commands.append(('K3s ' + wanted['k3s']['version'], 'k3s'))
    values = (KIT / 'deploy/charts/hakopod-platform/values.yaml').read_text()
    if container_image('haproxy-controller', 'hakopod-ingress-kubernetes-ingress', 'kubernetes-ingress-controller').rsplit('@', 1)[-1] not in values:
        commands.append(('HAProxy', 'ingress'))
    installed = container_image('cert-manager', 'hakopod-cert-manager', 'cert-manager-controller')
    if installed and installed.rsplit('@', 1)[-1] not in (KIT / 'deploy/cert-manager/values.yaml').read_text(): commands.append(('cert-manager', 'cert-manager'))
    if config.get('database_mode', 'managed') == 'managed' and container_image('hakopod-system', 'postgres', 'postgres') != wanted['postgres']:
        commands.append(('PostgreSQL ' + wanted['postgres'].split(':')[1].split('@')[0], 'database'))
    if commands:
        print('\nNewer versions of these parts are ready to install. Each command says what it interrupts and asks first:')
        for label, component in commands: print('  ' + label.ljust(28) + COMMAND + component)


def configuration():
    config, marker = json.loads(maintenance.CONFIG.read_text()), json.loads(maintenance.MARKER.read_text())
    if not marker.get('completed') or config.get('deployment_mode', 'self-hosted') != 'self-hosted':
        raise ValueError('Updates require a completed self-hosted installation')
    if KIT.name != 'hakopod_' + maintenance.current() + '_installer':
        raise ValueError('Use the installer kit of the installed release: ' + COMMAND + 'COMPONENT')
    return config


def apply(component):
    config = configuration()
    def stopped(number, _): raise Interrupted('Interrupted by ' + signal.Signals(number).name)
    for number in STOPS: signal.signal(number, stopped)
    try: lock = locks.acquire(maintenance.INSTALL_LOCK)
    except BlockingIOError: raise ValueError('Another installer, module or upgrade is running; retry when it finishes') from None
    with lock: UPDATES[component](config)
    return config


def after_upgrade():
    """The upgrade itself succeeded; a failure here leaves the old runtime in use and says so."""
    try: config = apply('runtime')
    except (ValueError, KeyError, OSError, subprocess.SubprocessError, Interrupted) as error:
        raise SystemExit('Hakopod was upgraded and is running, but its runtime was not updated: ' + str(error)
                         + '\nRetry with: ' + COMMAND + 'runtime') from None
    print_remaining(config)


def cli(component, yes=False, dry_run=False):
    try:
        if component not in UPDATES: raise ValueError('Choose one of: ' + ', '.join(UPDATES))
        if os.geteuid() != 0: raise ValueError('Run the update as root')
        os.umask(0o077)
        maintenance.STATE.mkdir(mode=0o700, parents=True, exist_ok=True)
        config = configuration()
        print(PLANS[component], flush=True)
        if dry_run:
            print('Dry run: nothing was changed.')
            return print_remaining(config)
        if not yes:
            print('Type update ' + component + ' to continue:', flush=True)
            if sys.stdin.readline().strip() != 'update ' + component: raise ValueError('Cancelled; nothing was changed')
        config = apply(component)
        if component == 'runtime': print_remaining(config)
    except (ValueError, KeyError, OSError, subprocess.SubprocessError, Interrupted) as error:
        raise SystemExit('Hakopod update: ' + (str(error) or type(error).__name__)) from None
