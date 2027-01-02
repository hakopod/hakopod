#!/usr/bin/env python3
"""Update what an installation runs on, from the verified kit of the installed release.

`runtime` replaces Node, Helm and the maintenance helper and follows every
command-line upgrade. K3s, HAProxy, cert-manager and PostgreSQL are separate,
because each briefly interrupts something. Every update downloads and checks
first, then changes one thing, checks it again and puts the old one back if
that fails or somebody stops it. No update restarts an application itself.

An update can also be killed, for example by a power cut. So "already up to
date" always means that the new version is running: the next run starts what
is stopped and finishes or undoes what was cut off.
"""
import contextlib
import ctypes
import errno
import http.client
import itertools
import json
import os
from pathlib import Path
import shutil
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
import stops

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
    'ingress': 'Update HAProxy. Public HTTP, HTTPS and TCP traffic to your applications stops while its pod is replaced, usually for less than a minute and longer on a busy server, '
               'and open connections close. The applications are not restarted.',
    'cert-manager': 'Update cert-manager. Certificates in use stay valid; new ones wait until it is back.',
    'database': 'Update the PostgreSQL pod that stores Hakopod\'s own data. The API and dashboard do not work for up to a minute. '
                'Your applications and their databases are not touched.',
}


# Commands inherit the lock, so that one which outlives a killed update still keeps others out.
LOCK_FILES = ()


class Undone(ValueError):
    """A failed update after which the previous version is back."""


class NotUndone(ValueError):
    """A failed update that could not be put back completely."""


def pins():
    return json.loads((KIT / 'installer/pins.json').read_text())


def run(*args, timeout=240):
    """Run a command; its error output is part of the reason when it fails.

    It gets its own session, because a Ctrl-C reaches the whole terminal. A stop
    request ends it, except inside stops.held(). Files instead of pipes let it
    finish when this process is killed.
    """
    name = Path(str(args[0])).name
    stops.check()
    with tempfile.TemporaryFile() as output, tempfile.TemporaryFile() as errors:
        process = subprocess.Popen([str(item) for item in args], stdin=subprocess.DEVNULL, stdout=output, stderr=errors,
                                   start_new_session=True, pass_fds=LOCK_FILES)
        try:
            deadline = time.monotonic() + timeout
            while True:
                try:
                    process.wait(0.2)
                    break
                except subprocess.TimeoutExpired: pass
                stops.check()
                if time.monotonic() > deadline: raise ValueError(f'{name} did not finish within {timeout} seconds')
        except BaseException:
            process.kill()
            process.wait()
            raise
        for stream in (output, errors): stream.seek(0)
        if process.returncode:
            lines = maintenance.redact_log(errors.read().decode(errors='replace').strip()[-600:]).splitlines()
            raise ValueError(name + ' failed' + (': ' + lines[-1].strip(' \t*') if lines else ''))
        return output.read().decode()


def read(*args):
    raw = run(*KUBE, *args, '-o', 'json', timeout=30)
    return json.loads(raw) if raw.strip() else {}


def wait_for(what, check, seconds):
    deadline = time.monotonic() + seconds
    while True:
        stops.check()
        try:
            if check(): return
            reason = ''
        except (OSError, ValueError, KeyError, http.client.HTTPException, subprocess.SubprocessError) as error:
            reason = ' (' + str(error)[:300] + ')'
        if time.monotonic() > deadline: raise ValueError(what + ' did not become ready in time' + reason)
        time.sleep(2)


def answers(check):
    """Whether a check passes, without hiding a stop request."""
    try: check()
    except stops.Interrupted: raise
    except ValueError: return False
    return True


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
                stops.check()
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
    # Filesystems without an atomic exchange; finish_exchange() covers a kill in between.
    aside = second.with_name(second.name + '.swap')
    first.rename(aside)
    second.rename(first)
    aside.rename(second)


def finish_exchange(installed):
    aside = installed.with_name(installed.name + '.swap')
    if aside.exists() and not installed.exists(): aside.rename(installed)


def previous_of(installed):
    return installed.with_name(installed.name + '.previous')


def discard(path):
    if path.is_dir() and not path.is_symlink(): shutil.rmtree(path)
    else: path.unlink(missing_ok=True)


class Steps:
    """Changes in order; a failure or stop request undoes the finished ones, newest first, and removes the prepared files."""
    def __init__(self, *prepared):
        self.undo, self.prepared = [], list(prepared)
        for path in prepared: discard(path)

    def replace(self, new, installed):
        """Swap in a prepared file or directory; the old one keeps its place beside it as NAME.previous."""
        previous = previous_of(installed)
        stops.check()
        discard(previous)
        os.sync()  # a power cut must not leave empty files under the installed name
        # Renamed before the exchange, so that a kill cannot leave the old version under a name that gets discarded.
        new.rename(previous)
        self.prepared.append(previous)
        exchange(previous, installed)
        self.undo.append(lambda: exchange(previous, installed))

    def write(self, path, text):
        previous = path.read_text()
        if previous == text: return
        host.write(path, text, 0o644)
        self.undo.append(lambda: host.write(path, previous, 0o644))

    def __enter__(self):
        return self

    def __exit__(self, kind, error, _):
        if kind is None: return False
        if isinstance(error, (Undone, NotUndone)) and not self.undo:
            for path in self.prepared: discard(path)
            return False
        failures = []
        # Finish putting things back, however often somebody asks to stop and even if the terminal is gone.
        with stops.held():
            reason = str(error).rstrip('.') if isinstance(error, (ValueError, OSError)) else kind.__name__
            if self.undo: stops.say(reason + '. Putting the previous version back. This can take a few minutes; please wait.')
            for action in reversed(self.undo):
                try: action()
                except Exception as failure: failures.append(str(failure).rstrip('.'))
        if failures:
            raise NotUndone(reason + '. Putting the previous version back also failed: ' + '; '.join(failures)
                            + '. The other version is kept beside the installed one, with a name ending in .previous. Run the same command again to repair it.') from error
        with contextlib.suppress(OSError):
            for path in self.prepared: discard(path)
        if self.undo: raise Undone(reason + '. The previous version is back in use.') from error
        raise ValueError(reason + '. Nothing was changed.') from error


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
    for path in TOOLS.glob('.update-*'): discard(path)  # left by a kill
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


def running_node():
    """The checksum of the Node that the dashboard process runs, which an exchange on disk does not change."""
    process = run('systemctl', 'show', '--property=MainPID', '--value', 'hakopod-dashboard', timeout=30).strip()
    try: return host.digest(Path('/proc') / process / 'exe')
    except OSError: return ''  # not running


def runtime(config):
    wanted, arch = pins(), host.architecture()
    helper = locks.HELPER
    for path in (TOOLS / 'node', TOOLS / 'helm', helper): finish_exchange(path)
    if not maintenance.accepted_k3s(wanted, arch, TOOLS / 'k3s'):
        raise ValueError('This release does not know the installed K3s, so its helper could not upgrade this server. Nothing was changed')
    free_space(1 << 30, '/opt/hakopod', '/var/lib/hakopod')
    maintenance.DOWNLOADS.mkdir(mode=0o700, parents=True, exist_ok=True)
    node, helm, new_helper = TOOLS / 'node.new', TOOLS / 'helm.new', helper.with_name('maintenance.new')
    unit, certificate = UNITS / 'hakopod-maintenance.service', UNITS / 'hakopod-dashboard-certificate.service'
    def restart(name): run('systemctl', 'restart', name)
    def dashboard(seconds=90): wait_for('The dashboard', lambda: maintenance.dashboard_health(config), seconds)
    def restart_dashboard():
        restart('hakopod-dashboard')
        dashboard()
    def restart_helper():
        run('systemctl', 'daemon-reload')
        restart('hakopod-maintenance')
    def helper_runs(digest):
        try: return helper_health().get('helper_sha256') == digest
        except (OSError, ValueError, http.client.HTTPException): return False
    changed = False
    with Steps(node, helm, new_helper) as steps:
        prepare_runtime(wanted, arch, node, helm, new_helper)
        def node_digest(directory): return host.digest(directory / 'bin/node')
        installed, previous = TOOLS / 'node', previous_of(TOOLS / 'node')
        if node_digest(node) != node_digest(installed):
            if not answers(lambda: dashboard(10)):
                print('The dashboard does not answer. Restarting it first.', flush=True)
                restart_dashboard()
            # Undone in reverse: the old Node returns first, then the dashboard restarts with it.
            steps.undo.append(restart_dashboard)
            steps.replace(node, installed)
            changed = True
            restart_dashboard()
        elif running_node() != node_digest(installed) or not answers(lambda: dashboard(10)):
            print('The dashboard does not run with the installed Node. Restarting it.', flush=True)
            # The update that installed this Node was cut off. Return to the old one only if this one does not work.
            with Steps() as repair, stops.held():
                if (previous / 'bin/node').is_file() and node_digest(previous) != node_digest(installed):
                    repair.undo += [restart_dashboard, lambda: exchange(previous, installed)]
                restart_dashboard()
            changed = True
        if host.digest(helm) != host.digest(TOOLS / 'helm'):
            steps.replace(helm, TOOLS / 'helm')
            changed = True
        service = (KIT / 'installer/hakopod-maintenance.service').read_text()
        timer_service = certificate_unit(certificate.read_text()) if certificate.is_file() else None
        digest = maintenance.helper_digest(new_helper)
        if not same_files(new_helper, helper) or unit.read_text() != service or timer_service and certificate.read_text() != timer_service:
            steps.undo.append(lambda: (restart_helper(), run('systemctl', 'is-active', 'hakopod-maintenance')))
            steps.write(unit, service)
            if timer_service: steps.write(certificate, timer_service)
            if not same_files(new_helper, helper): steps.replace(new_helper, helper)
            restart_helper()
            changed = True
        elif not helper_runs(digest):
            print('The maintenance helper that runs is not the installed one. Restarting it.', flush=True)
            lock = locks.Lock()
            try:
                # An older one only knows the lock in /run/lock. Do not end an upgrade that it is running.
                locks.take_legacy(lock, locks.LEGACY_LOCK)
                restart_helper()
            except BlockingIOError: raise ValueError('The maintenance helper is running an upgrade; retry when it finishes') from None
            finally: lock.close()
            changed = True
        wait_for('The maintenance helper', lambda: helper_runs(digest), 60)
        run('systemctl', 'start', 'hakopod-api')  # not part of this update, but it can have stopped; see start_api()
    maintenance.settle_state()
    for path in (node, helm, new_helper): discard(path)
    try: prune_downloads(wanted, arch)
    except (OSError, ValueError, KeyError) as error: print('Could not remove older downloads: ' + str(error))
    print(f'Node {wanted["node"]["version"]}, Helm {wanted["helm"]["version"]} and the maintenance helper are up to date.' if changed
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
    wanted, arch, node = pins(), host.architecture(), config['node_name']
    pin, version = wanted['k3s'][arch], wanted['k3s']['version']
    binary, new = TOOLS / 'k3s', TOOLS / 'k3s.new'
    previous = previous_of(binary)
    versions = {pin['sha256']: version, **{item[arch]: item['version'] for item in wanted['k3s'].get('also_accepted', [])}}
    finish_exchange(binary)
    installed = versions.get(host.digest(binary))
    if installed is None: raise ValueError('The installed K3s is not one this release can update')

    def stop(): run('systemctl', 'stop', 'hakopod-k3s')
    def start(expected):
        # The unit reports ready only after K3s does, and gives up after five minutes.
        with contextlib.suppress(ValueError): run('systemctl', 'reset-failed', 'hakopod-k3s', timeout=30)
        run('systemctl', 'start', 'hakopod-k3s', timeout=360)
        wait_for('K3s', lambda: kubernetes_ready(node, expected), 300)
        start_api()

    if not answers(lambda: wait_for('K3s', lambda: kubernetes_ready(node, installed), 20)):
        print('K3s ' + installed + ' is installed but not running. Starting it.', flush=True)
        # A stop request waits: the server needs K3s. Return to the old version only if this one does not start.
        with Steps() as steps, stops.held():
            old = versions.get(host.digest(previous)) if installed == version and previous.is_file() else None
            if old: steps.undo += [lambda: start(old), lambda: exchange(previous, binary), stop]
            # Running, but with another version than the installed one.
            if answers(lambda: wait_for('K3s', lambda: kubernetes_ready(node), 0)): stop()
            start(installed)
    start_api()
    if installed == version: return print('K3s ' + version + ' is installed and running.')

    load = os.getloadavg()[0]
    if load > 2 * os.cpu_count():
        # K3s takes over the running containers at its start and restarts those that do not answer within seconds.
        raise ValueError(f'The server is too busy to restart K3s safely (load {load:.0f} on {os.cpu_count()} processors). Nothing was changed; retry at a quieter moment')
    datastore = K3S_DATA / 'server/db'
    size = sum(path.stat().st_size for path in datastore.rglob('*') if path.is_file())
    for path in maintenance.STATE.glob('backup-k3s-*.partial'): discard(path)
    free_space((1 << 30) + size, '/opt/hakopod', '/var/lib/hakopod')
    name = 'backup-k3s-' + time.strftime('%Y%m%d%H%M%S')
    # An update that was stopped in the same second may have left its copy.
    backup = next(path for path in (maintenance.STATE / (name + (f'-{number}' if number else '')) for number in itertools.count()) if not path.exists())
    partial = backup.with_name(backup.name + '.partial')
    with Steps(new, partial) as steps:
        print('Downloading K3s ' + version, flush=True)
        download(pin['url'], pin['sha256'], new)
        new.chmod(0o755)
        if version not in run(new, '--version', timeout=60): raise ValueError('The downloaded K3s does not start')
        host.prompt_node_reports(K3S_DATA / 'agent/etc/kubelet.conf.d')  # read at the start below
        print('Stopping K3s; applications keep serving', flush=True)
        steps.undo.append(lambda: start(installed))
        stop()
        shutil.copytree(datastore, partial)
        partial.rename(backup)
        steps.replace(new, binary)
        steps.undo.append(stop)
        start(version)
    print('K3s ' + version + ' is running. A copy of its datastore from before the update is in ' + str(backup) + '.')


def pull(image):
    """Fetch an image while the old one still serves, so the interruption stays short."""
    registry, separator, _ = image.partition('/')
    if not separator: image = 'docker.io/library/' + image
    elif '.' not in registry: image = 'docker.io/' + image
    run(TOOLS / 'k3s', 'crictl', '--config', K3S_DATA / 'agent/etc/crictl.yaml', 'pull', image, timeout=600)


def helm_output(command, **_):
    return run(*command, timeout=60)


def helm_change(*command):
    """Let Helm finish or undo its own work. If it is ended halfway, it refuses every later change."""
    with stops.held(): run(*command, timeout=1500 if command[0] == HELM[0] else 60)


def upgrade_chart(name, namespace, chart, values):
    print('Updating ' + name, flush=True)
    helm_change(*HELM, 'upgrade', name, chart, '--namespace', namespace, '--values', values, '--atomic', '--wait', '--timeout', '4m')


def rollout(namespace, deployment, seconds):
    run(*[item for item in KUBE if not item.startswith('--request-timeout')], '-n', namespace, 'rollout', 'status',
        'deployment/' + deployment, f'--timeout={seconds}s', timeout=seconds + 30)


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


def update_chart(label, name, namespace, chart, values, change, settle):
    """Update a release with change(), unless the wanted images already run.

    settle() finishes what an interrupted or failed change of the release left behind."""
    wanted = chart_images(name, namespace, chart, values)
    def current(): return {deployment: {part: container_image(namespace, deployment, part) for part in parts} for deployment, parts in wanted.items()}
    def ready():
        for deployment in wanted: rollout(namespace, deployment, 120)
    if current() == wanted:
        ready()
        return print(label + ' is already up to date.')
    for image in sorted({image for parts in wanted.values() for image in parts.values()}): pull(image)
    try: change()
    except stops.Interrupted: raise
    except ValueError as error:
        # Helm returns to the old version itself; make sure, also when Helm was ended.
        settle()
        raise ValueError(str(error).rstrip('.') + '. The previous version is back in use.') from None
    # The update is complete now, so a stop request came too late to matter.
    with stops.held():
        if current() != wanted: raise ValueError(label + ' does not run the expected version')
        ready()
    print(label + ' is up to date.')


def ingress(config):
    require_runtime()
    modules.refuse_harmful_annotations(read)
    chart = KIT / 'deploy/charts/hakopod-platform'
    def settle():
        with stops.held(): modules.settle_ingress(read, helm_change, helm_output)
    settle()
    with tempfile.TemporaryDirectory(prefix='hakopod-update-') as temporary:
        values = Path(temporary) / 'haproxy.json'
        def write():
            merged, live = modules.ingress_values(read, helm_output)
            values.write_text(json.dumps(merged))
            return live
        def change():
            # Read again after the download, so settings saved meanwhile are included.
            live, succeeded = write(), False
            try:
                upgrade_chart('hakopod-ingress', 'haproxy-controller', chart, values)
                succeeded = True
            finally:
                with stops.held(): modules.keep_ingress_config(live, read, helm_change, succeeded)
        write()
        modules.INGRESS_COPY.unlink()  # nothing changes yet
        update_chart('HAProxy', 'hakopod-ingress', 'haproxy-controller', chart, values, change, settle)


def cert_manager(config):
    require_runtime()
    folder = KIT / 'deploy/cert-manager'
    digest, name = (folder / 'checksums.sha256').read_text().split()
    if host.digest(folder / name) != digest: raise ValueError('The cert-manager chart does not match its checksum')
    chart, values = folder / name, folder / 'values.yaml'
    def settle():
        with stops.held(): modules.settle_release('cert-manager', 'hakopod-cert-manager', 'cert-manager', helm_change, helm_output)
    settle()
    update_chart('cert-manager', 'hakopod-cert-manager', 'cert-manager', chart, values,
                 lambda: upgrade_chart('hakopod-cert-manager', 'cert-manager', chart, values), settle)


def previous_postgres():
    """The accepted image that the PostgreSQL deployment ran last, for an update that was cut off."""
    sets = [item for item in read(*SYSTEM, 'get', 'replicasets')['items']
            if any(owner['kind'] == 'Deployment' and owner['name'] == 'postgres' for owner in item['metadata'].get('ownerReferences', []))]
    sets.sort(key=lambda item: int(item['metadata'].get('annotations', {}).get('deployment.kubernetes.io/revision', 0)), reverse=True)
    images = [part['image'] for item in sets for part in item['spec']['template']['spec']['containers'] if part['name'] == 'postgres']
    return next((image for image in images if image in pins()['postgres_also_accepted']), None)


def database(config):
    require_runtime()
    if config.get('database_mode', 'managed') != 'managed': raise ValueError('This installation uses its own PostgreSQL server; update that one yourself')
    image, installed = pins()['postgres'], container_image('hakopod-system', 'postgres', 'postgres')

    if installed not in (image, *pins()['postgres_also_accepted']): raise ValueError('The installed PostgreSQL image is not one this release can update')

    def switch(value):
        run('systemctl', 'stop', 'hakopod-api')
        try:
            run(*KUBE, *SYSTEM, 'set', 'image', 'deployment/postgres', 'postgres=' + value, '--field-manager=hakopod-installer')
            rollout('hakopod-system', 'postgres', 180)
        finally: run('systemctl', 'start', 'hakopod-api')
        start_api()
    if not answers(lambda: rollout('hakopod-system', 'postgres', 180)):
        with Steps() as steps:
            old = previous_postgres() if installed == image else None
            if old: steps.undo.append(lambda: switch(old))
            raise ValueError('PostgreSQL does not become ready')
    start_api()
    if installed == image: return print('PostgreSQL is already up to date.')
    pull(image)
    backup = maintenance.STATE / ('backup-' + str(time.time_ns()))
    backup.mkdir(mode=0o700, parents=True)
    maintenance.backup(config, backup)
    os.sync()  # a power cut during the change must leave a complete backup
    with Steps() as steps:
        stops.check()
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
    def cut_off(name, namespace): return modules.release_status(name, namespace, helm_output) not in ('', 'deployed')
    if (container_image('haproxy-controller', 'hakopod-ingress-kubernetes-ingress', 'kubernetes-ingress-controller').rsplit('@', 1)[-1] not in values
            or cut_off('hakopod-ingress', 'haproxy-controller')):
        commands.append(('HAProxy', 'ingress'))
    installed = container_image('cert-manager', 'hakopod-cert-manager', 'cert-manager-controller')
    if installed and (installed.rsplit('@', 1)[-1] not in (KIT / 'deploy/cert-manager/values.yaml').read_text()
                      or cut_off('hakopod-cert-manager', 'cert-manager')): commands.append(('cert-manager', 'cert-manager'))
    if config.get('database_mode', 'managed') == 'managed' and container_image('hakopod-system', 'postgres', 'postgres') != wanted['postgres']:
        commands.append(('PostgreSQL ' + wanted['postgres'].split(':')[1].split('@')[0], 'database'))
    if commands:
        print('\nThese parts have a newer version or an unfinished update. Each command says what it interrupts and asks first:')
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
    global LOCK_FILES
    stops.install()
    try: lock = locks.acquire(maintenance.INSTALL_LOCK)
    except BlockingIOError: raise ValueError('Another installer, module or upgrade is running; retry when it finishes') from None
    with lock:
        LOCK_FILES = tuple(getattr(lock, 'descriptors', ()))
        try: UPDATES[component](config)
        finally: LOCK_FILES = ()
    return config


def after_upgrade():
    """The upgrade itself succeeded; a failure here leaves the old runtime in use and says so."""
    try: config = apply('runtime')
    except (ValueError, KeyError, OSError, subprocess.SubprocessError) as error:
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
    except KeyboardInterrupt: raise SystemExit('Hakopod update: Cancelled; nothing was changed') from None
    except (ValueError, KeyError, OSError, subprocess.SubprocessError) as error:
        if isinstance(error, stops.Interrupted): error = str(error) + '. The installed versions did not change.'
        raise SystemExit('Hakopod update: ' + (str(error) or type(error).__name__)) from None
