#!/usr/bin/env python3
"""Installer validation/rendering. No shell evaluation; Python standard library only."""
import argparse
import base64
import hashlib
import ipaddress
import importlib.util
import json
import os
from pathlib import Path, PurePosixPath
import platform
import pwd
import re
import secrets
import shutil
import socket
import stat
import subprocess
import sys
import tarfile
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
database_spec = importlib.util.spec_from_file_location('installer_database', HERE / 'database.py')
database = importlib.util.module_from_spec(database_spec)
sys.modules[database_spec.name] = database
database_spec.loader.exec_module(database)
oauth_spec = importlib.util.spec_from_file_location('installer_oauth', HERE / 'oauth.py')
oauth = importlib.util.module_from_spec(oauth_spec)
oauth_spec.loader.exec_module(oauth)
PINS = json.loads((HERE / 'pins.json').read_text())
DEFAULTS = dict(schema_version=1, version='0.1.0-dev', app_domain='', node_ip='',
    node_name='hakopod-server', supervisor_host='', dashboard_mode='ssh',
    dashboard_origin='http://localhost:3000', dashboard_port=3000,
    dashboard_certificate='provided',
    tls_cert_file='', tls_key_file='', acme='production', acme_email='', storage=False,
    k3s_memory_mib=2048, api_memory_mib=256, dashboard_memory_mib=320,
    database_mode='managed', database_url_file='', database_ca_file='', install_docker=False,
    postgres_memory_mib=256, max_pods=50, deployment_mode='self-hosted', public_tcp_ports=[], oauth={})
LABEL = 'hakopod.com/installation'
ROOTS = ('/etc/hakopod', '/opt/hakopod', '/var/lib/hakopod')
PODS_DIR = Path('/var/log/pods')
LOG_DIR = Path('/var/log')
APP_LOGS = Path('/var/lib/hakopod/app-logs')
API_RW = '/var/lib/hakopod/backups /var/lib/hakopod/app-logs'
UNITS = ('hakopod-k3s', 'hakopod-api', 'hakopod-dashboard', 'hakopod-dashboard-certificate')

# Gives a restricted unit the root-only directory of the installation lock (locks.py).
LOCK_DIRECTORY = 'RuntimeDirectory=hakopod\nRuntimeDirectoryMode=0700\nRuntimeDirectoryPreserve=yes\n'

def fail(message):
    raise ValueError(message)

def dashboard_tls_paths(config, root=Path('/etc/hakopod')):
    """Use the same certificate generation for serving and checking HTTPS."""
    directory = Path(root)
    if config.get('dashboard_certificate', 'provided') == 'letsencrypt':
        directory /= 'dashboard-tls/current'
    return directory / 'dashboard.crt', directory / 'dashboard.key'

def no_duplicates(pairs):
    result = {}
    for key, value in pairs:
        if key in result: fail('Duplicate JSON key: ' + key)
        result[key] = value
    return result

def read_json(path):
    if Path(path).stat().st_size > 65536: fail('Configuration exceeds 64 KiB')
    return json.loads(Path(path).read_text(), object_pairs_hook=no_duplicates)

def dns(value):
    return (isinstance(value, str) and len(value) <= 190 and
        re.fullmatch(r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*', value))

def config(path):
    incoming = read_json(path)
    if not isinstance(incoming, dict): fail('Expected a JSON object')
    unknown = set(incoming) - set(DEFAULTS)
    if unknown: fail('Unknown configuration keys: ' + ', '.join(sorted(unknown)))
    c = dict(DEFAULTS, **incoming)
    for key, default in DEFAULTS.items():
        if type(c[key]) is not type(default): fail(key + ' has the wrong value type')
        if isinstance(c[key], str) and (len(c[key]) > 1024 or any(ord(ch) < 32 for ch in c[key])):
            fail(key + ' contains control characters or is too long')
    if c['schema_version'] != 1: fail('Only schema_version 1 is supported')
    if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]{0,63}', c['version']): fail('Invalid version')
    if not dns(c['app_domain']) or '.' not in c['app_domain']: fail('app_domain must be an operator-owned DNS subdomain')
    if not dns(c['node_name']) or len(c['node_name']) > 63: fail('Invalid node_name')
    try: address = ipaddress.IPv4Address(c['node_ip'])
    except ValueError: fail('node_ip must be the server IPv4 address reachable by workers')
    if address.is_loopback or address.is_unspecified or address.is_multicast: fail('node_ip must be a unicast nonloopback IPv4 address')
    if not c['supervisor_host']: c['supervisor_host'] = c['node_ip']
    if not dns(c['supervisor_host']): fail('supervisor_host must be a DNS name or IPv4 address, without a port')
    for key, low, high in [('dashboard_port', 1024, 65535), ('k3s_memory_mib', 1536, 65536),
            ('api_memory_mib', 256, 4096), ('dashboard_memory_mib', 256, 4096),
            ('postgres_memory_mib', 192, 4096), ('max_pods', 20, 250)]:
        if not low <= c[key] <= high: fail(f'{key} must be {low}–{high}')
    if c['deployment_mode'] not in ('self-hosted', 'managed-cloud'):
        fail('deployment_mode must be self-hosted or managed-cloud')
    c['public_tcp_ports'] = public_tcp_ports(c, c['public_tcp_ports'])
    if c['dashboard_port'] in (6443, 10250, 8080, 8082): fail('dashboard_port conflicts with a platform port')
    origin = urlsplit(c['dashboard_origin'])
    try: port = origin.port
    except ValueError: fail('Invalid dashboard origin port')
    if origin.username or origin.password or origin.path or origin.query or origin.fragment:
        fail('dashboard_origin must be an origin without path, credentials, query or fragment')
    if c['dashboard_certificate'] not in ('provided', 'letsencrypt'):
        fail('dashboard_certificate must be provided or letsencrypt')
    if c['dashboard_mode'] == 'ssh':
        if c['dashboard_certificate'] != 'provided': fail('Let\'s Encrypt requires dashboard_mode=https')
        if origin.scheme != 'http' or origin.hostname not in ('localhost', '127.0.0.1') or port != c['dashboard_port']:
            fail('SSH mode requires http://localhost:<dashboard_port> or http://127.0.0.1:<dashboard_port>')
        if c['tls_cert_file'] or c['tls_key_file']: fail('TLS file inputs require dashboard_mode=https')
    elif c['dashboard_mode'] == 'https':
        if origin.scheme != 'https' or not dns(origin.hostname) or (port or 443) != c['dashboard_port']:
            fail('HTTPS mode requires a DNS origin with the configured dashboard_port')
        if origin.hostname == c['app_domain'] or origin.hostname.endswith('.' + c['app_domain']):
            fail('Dashboard must have a separate origin outside the application domain')
        if c['dashboard_certificate'] == 'provided':
            for key in ('tls_cert_file', 'tls_key_file'):
                if not c[key].startswith('/') or not re.fullmatch(r'/[A-Za-z0-9_./-]+', c[key]):
                    fail(key + ' must be an absolute file path without whitespace')
        elif c['tls_cert_file'] or c['tls_key_file']:
            fail('Let\'s Encrypt mode does not take certificate or key files')
        if c['dashboard_certificate'] == 'letsencrypt':
            if '.' not in origin.hostname: fail('Let\'s Encrypt requires a public dashboard DNS hostname')
            try: ipaddress.ip_address(origin.hostname)
            except ValueError: pass
            else: fail('Let\'s Encrypt requires a dashboard DNS hostname, not an IP address')
    else: fail('dashboard_mode must be ssh or https')
    if c['acme'] not in ('off', 'staging', 'production'): fail('acme must be off, staging or production')
    if (c['acme'] != 'off' or c['dashboard_certificate'] == 'letsencrypt') and not re.fullmatch(r'[^\s@]+@[^\s@]+\.[^\s@]+', c['acme_email']):
        fail('ACME needs an operator-provided acme_email')
    c['oauth'] = oauth.configured(c['oauth'])
    database.validate_config(c, inspect_files=False)
    return c

def public_tcp_ports(c, ports):
    """Validate an installation's public TCP allowlist; also used after install."""
    if c['deployment_mode'] == 'managed-cloud' and ports:
        fail('managed-cloud does not support public_tcp_ports; private TCP service ports remain available')
    reserved = {22, 53, 80, 443, 1024, 1042, 2379, 2380, 6060, 6443, 8080, 8082, 8443, 10250, c['dashboard_port']}
    if len(ports) > 256 or any(type(port) is not int or not 1 <= port <= 65535 or port in reserved for port in ports):
        fail('public_tcp_ports requires at most 256 non-platform TCP ports between 1 and 65535')
    if len(set(ports)) != len(ports): fail('public_tcp_ports must not contain duplicates')
    return sorted(ports)

def port_free(port):
    for family, address in ((socket.AF_INET, '0.0.0.0'), (socket.AF_INET6, '::')):
        try:
            with socket.socket(family, socket.SOCK_STREAM) as s:
                # Closed connections may hold the port for a minute. Only a listening program makes it busy.
                if sys.platform == 'linux': s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                if family == socket.AF_INET6: s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
                s.bind((address, port))
        except OSError as error:
            if error.errno not in (97, 99): return False
    return True

def architecture(value=None):
    value = value or platform.machine()
    aliases = {'x86_64': 'amd64', 'amd64': 'amd64', 'aarch64': 'arm64', 'arm64': 'arm64'}
    if value not in aliases: fail('Supported architectures are Linux amd64 and arm64')
    return aliases[value]

def digest(path):
    h = hashlib.sha256()
    with Path(path).open('rb') as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b''): h.update(block)
    return h.hexdigest()

def fingerprint(c, arch, artifacts):
    # Moving the same verified input bytes does not invalidate a resume.
    canonical = dict(c, oauth=oauth.canonical(c.get('oauth', {})))
    # Preserve fingerprints of existing SSH/supplied-certificate installations.
    if canonical.get('dashboard_certificate') == 'provided': canonical.pop('dashboard_certificate')
    return hashlib.sha256(json.dumps(dict(config=canonical, arch=arch, artifacts=artifacts,
        pins=PINS), sort_keys=True).encode()).hexdigest()

def regular(path, private=False):
    p = Path(path)
    if p.is_symlink() or not p.is_file(): fail('Expected a regular non-symlink file: ' + str(path))
    if private and p.stat().st_mode & 0o077: fail('Secret file must have mode0600 or0400: ' + str(path))
    return p

def artifacts(directory, c, arch):
    directory = Path(directory).resolve(strict=True)
    hashes = {}
    for line in regular(directory / 'SHA256SUMS').read_text().splitlines():
        match = re.fullmatch(r'([0-9a-f]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)', line)
        if not match or match[2] in hashes: fail('Invalid or duplicate SHA256SUMS entry')
        hashes[match[2]] = match[1]
    wanted = [f'hakopod_{c["version"]}_linux_{arch}.tar.gz', f'hakopod_{c["version"]}_dashboard.tar.gz']
    verified = {}
    for name in wanted:
        if name not in hashes: fail('Missing checksum for ' + name + '; build both local release artifacts first')
        actual = digest(regular(directory / name))
        if actual != hashes[name]: fail('Artifact checksum mismatch: ' + name)
        verified[name] = actual
    return verified

def unpack(source, destination, expected_root):
    """Validate all members before writing; safe internal symlinks are last."""
    destination = Path(destination)
    if destination.exists() and any(destination.iterdir()): fail('Extraction destination must be empty')
    with tarfile.open(source) as archive:
        members = archive.getmembers()
        if len(members) > 50000 or sum(x.size for x in members) > 1024 ** 3: fail('Archive exceeds extraction bounds')
        paths, links = set(), set()
        for member in members:
            path = PurePosixPath(member.name)
            if path.is_absolute() or '..' in path.parts or not path.parts or path.parts[0] != expected_root or '\\' in member.name:
                fail('Unsafe or unexpected archive path')
            if str(path) in paths: fail('Duplicate archive path')
            paths.add(str(path))
            if not (member.isfile() or member.isdir() or member.issym()): fail('Archive has a device, hardlink or unsupported entry')
            if member.issym():
                if PurePosixPath(member.linkname).is_absolute(): fail('Absolute archive symlink')
                target = os.path.normpath(str(path.parent / member.linkname))
                if not target.startswith(expected_root + '/') or '\\' in target: fail('Archive symlink escapes bundle')
                links.add(str(path))
        for name in paths:
            if any(str(parent) in links for parent in PurePosixPath(name).parents): fail('Archive entry is beneath a symlink')
        for member in members:
            if member.issym(): continue
            path = destination / member.name
            path.parent.mkdir(parents=True, exist_ok=True)
            if member.isdir(): path.mkdir(exist_ok=True)
            else:
                with archive.extractfile(member) as src, path.open('xb') as dst: shutil.copyfileobj(src, dst, 1024 * 1024)
                path.chmod(0o755 if member.mode & 0o111 else 0o644)
        for member in members:
            if member.issym():
                path = destination / member.name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.symlink_to(member.linkname)
                if not path.resolve().is_relative_to((destination / expected_root).resolve()): fail('Symlink chain escapes bundle')
        # Installer umask077 must not make copied runtime directories inaccessible
        # to the separate service users. Archive files keep explicit safe modes.
        for directory, _, _ in os.walk(destination, followlinks=False): os.chmod(directory, 0o755)

def plan(c, arch, directory):
    verified = artifacts(directory, c, arch)
    print(f'Hakopod {c["version"]}, Linux/{arch}; local artifacts verified against supplied SHA256SUMS.')
    print('This is a review plan. No host paths, services, credentials or cluster resources are changed.')
    print('Deployment mode: ' + c['deployment_mode'] + ('; public TCP is unavailable; private service ports remain available.' if c['deployment_mode'] == 'managed-cloud' else '; administrators provision public TCP ports explicitly.'))
    print('Install: dedicated K3s ' + PINS['k3s']['version'] + ', Helm ' + PINS['helm']['version'] + ', Node LTS ' + PINS['node']['version'])
    print(f'Node: {c["node_name"]} / {c["node_ip"]}; workers connect to https://{c["supervisor_host"]}:6443')
    print('Data: /var/lib/hakopod; configuration/secrets: /etc/hakopod; binaries: /opt/hakopod')
    print('Historic logs: read-only ACL (rX, plus default ACL) for hakopod-api on /var/log/pods, traverse (o+x) on /var/log, and a private /var/lib/hakopod/app-logs (hakopod-api, 0700) added to the API ReadWritePaths; kubelet container-log-max-size=20Mi.')
    print('K3s encryption at rest; Traefik, ServiceLB and default storage disabled. No adoption of another cluster.')
    print('HAProxy: one controller pinned to this node; host ports80/443; private administration/metrics.')
    if c['public_tcp_ports']: print('Additional TCP host ports: ' + ', '.join(map(str, c['public_tcp_ports'])) + '; firewall remains operator-managed; applications must claim listeners explicitly.')
    print('Serverless HTTP: activation gateway on ' + c['node_ip'] + ':8082; keep TCP8082 private to cluster nodes/pods, not public ingress.')
    print('Application DNS: *.' + c['app_domain'] + ' → operator-managed public IP/NAT; DNS/firewall unchanged.')
    print('Dashboard: ' + c['dashboard_origin'] + (' via SSH tunnel; API127.0.0.1:8080' if c['dashboard_mode'] == 'ssh' else '; ' + ('Let\'s Encrypt with automatic renewal' if c['dashboard_certificate'] == 'letsencrypt' else 'supplied certificate') + '; API127.0.0.1:8080'))
    if c['database_mode'] == 'managed':
        print('PostgreSQL: installer-owned K3s pod, static 20 GiB local PV (Retain), private service 10.43.0.20:5432.')
    else:
        print('PostgreSQL: existing ' + c['database_mode'] + ' dedicated database from a protected URL file; ownership, permissions and empty schema checked before installation.')
        if c['database_mode'] == 'external': print('External database requires verified TLS; the installer never creates or changes cloud resources.')
    print('Local application storage: ' + ('enabled, node-local Delete reclaim' if c['storage'] else 'off'))
    print('ACME: ' + c['acme'] + ('; staging certificates are untrusted by browsers' if c['acme'] == 'staging' else ''))
    database_cap = f', PostgreSQL {c["postgres_memory_mib"]} MiB' if c['database_mode'] == 'managed' else ''
    print(f'Hard memory limits: K3s {c["k3s_memory_mib"]} MiB, API {c["api_memory_mib"]} MiB, dashboard {c["dashboard_memory_mib"]} MiB{database_cap}, HAProxy 256 MiB.')
    print('API: GOMEMLIMIT192MiB /2 processors; dashboard JS heap192MiB. At least4GiB RAM and30GiB free disk; workload capacity is additional.')
    print('OAuth login: ' + (', '.join(c.get('oauth', {})) or 'not configured') + '; self-hosted enrollment still requires first-owner setup or an explicit invitation.')
    print('Only a random setup token is generated. Choose your own name, email and password in the dashboard.')
    print('Upstream binaries use checked-in hashes. Local SHA256SUMS must come from your trusted build; they are not signatures.')
    print('Config/artifact fingerprint: ' + fingerprint(c, arch, verified))

def no_symlink_ancestors(path):
    for p in (Path(path), *Path(path).parents):
        if p.is_symlink(): fail('Refusing symlink in installation path: ' + str(p))

def platform_preflight(c, arch):
    if platform.system() != 'Linux': fail('Installation requires a supported Linux host; use --dry-run for cross-platform review')
    if os.geteuid() != 0: fail('Installation requires root; --dry-run does not')
    if architecture() != arch: fail('Target architecture differs from this Linux host')
    os_info = {}
    for line in Path('/etc/os-release').read_text().splitlines():
        if '=' in line:
            key, value = line.split('=', 1); os_info[key] = value.strip('"')
    supported = (os_info.get('ID') == 'ubuntu' and os_info.get('VERSION_ID') in ('24.04', '26.04')) or (os_info.get('ID') == 'debian' and os_info.get('VERSION_ID') in ('12', '13'))
    if not supported: fail('Supported host OS: Ubuntu24.04/26.04 or Debian12/13 with systemd and cgroupv2')
    if not Path('/run/systemd/system').is_dir() or not Path('/sys/fs/cgroup/cgroup.controllers').is_file(): fail('A running systemd host with cgroupv2 is required; ordinary containers are only suitable for dry-run tests')
    if len(Path('/proc/swaps').read_text().splitlines()) > 1:
        fail('Disable swap explicitly before installation; installer does not change swap configuration')
    memory = int(re.search(r'^MemTotal:\s+(\d+)', Path('/proc/meminfo').read_text(), re.M)[1]) // 1024
    database_memory = c['postgres_memory_mib'] if c['database_mode'] == 'managed' else 0
    required = max(3900, c['k3s_memory_mib'] + c['api_memory_mib'] + c['dashboard_memory_mib'] + database_memory + 768 + (384 if c['acme'] != 'off' or c['dashboard_certificate'] == 'letsencrypt' else 0))
    if memory < required: fail(f'Host has {memory} MiB RAM; this configuration requires at least {required} MiB plus application capacity')
    if shutil.disk_usage('/var/lib').free < 30 * 1024 ** 3: fail('At least 30 GiB free disk is required under /var/lib')


def preflight(c, arch, resume, directory):
    platform_preflight(c, arch)
    for command in ('systemctl', 'curl', 'ip', 'openssl', 'flock', 'useradd', 'getent', 'mount', 'modprobe', 'sha256sum'):
        if not shutil.which(command): fail('Prerequisite package did not provide: ' + command)
    addresses = json.loads(subprocess.check_output(['ip', '-j', 'address', 'show'], text=True))
    if not any(x.get('local') == c['node_ip'] for item in addresses for x in item.get('addr_info', [])):
        fail('node_ip is not assigned to a local interface')
    for root in ROOTS: no_symlink_ancestors(root)
    marker = Path('/etc/hakopod/installation.json')
    saved_database = False
    if marker.exists():
        regular(marker, True)
        if not resume: fail('An installation marker exists; use --resume with the original inputs')
        saved_database = verify_resume(c, arch, directory).get('secrets_created', False)
    else:
        if resume: fail('--resume requires the original installation marker')
        for root in ROOTS:
            if Path(root).exists(): fail('Refusing an unowned installation path: ' + root)
        for path in ('/etc/rancher/k3s', '/var/lib/rancher/k3s', '/etc/kubernetes', '/var/lib/etcd', '/usr/local/bin/k3s'):
            if Path(path).exists(): fail('Existing Kubernetes state detected; use a fresh dedicated host: ' + path)
        for unit in (*UNITS, 'k3s', 'k3s-agent', 'kubelet', 'rke2-server', 'rke2-agent'):
            state = subprocess.run(['systemctl', 'show', unit, '--property=LoadState', '--value'], capture_output=True, text=True).stdout.strip()
            if state and state != 'not-found': fail('Refusing existing service: ' + unit)
        for user in ('hakopod-api', 'hakopod-dashboard'):
            if subprocess.run(['getent', 'passwd', user], stdout=subprocess.DEVNULL).returncode == 0: fail('Refusing existing service account: ' + user)
        for port in (80, 443, 6443, 8080, 8082, 10250, c['dashboard_port'], *c['public_tcp_ports']):
            if not port_free(port): fail(f'Port {port} is already in use')
        routes = json.loads(subprocess.check_output(['ip', '-j', 'route', 'show', 'table', 'all'], text=True))
        for route in routes:
            if route.get('dst', 'default') == 'default': continue
            try: network = ipaddress.ip_network(route['dst'], strict=False)
            except ValueError: continue
            if network.version == 4 and any(network.overlaps(ipaddress.ip_network(cidr)) for cidr in ('10.42.0.0/16', '10.43.0.0/16')):
                fail('Existing route overlaps the fixed K3s pod/service CIDRs; use a fresh network')
    if c['dashboard_mode'] == 'https' and c['dashboard_certificate'] == 'provided':
        cert_path, key_path = c['tls_cert_file'], c['tls_key_file']
        if resume and Path('/etc/hakopod/dashboard.crt').is_file() and Path('/etc/hakopod/dashboard.key').is_file():
            cert_path, key_path = '/etc/hakopod/dashboard.crt', '/etc/hakopod/dashboard.key'
        cert = regular(cert_path); key = regular(key_path, True)
        subprocess.run(['openssl', 'x509', '-in', str(cert), '-noout', '-checkend', '86400'], check=True, stdout=subprocess.DEVNULL)
        subprocess.run(['openssl', 'x509', '-in', str(cert), '-noout', '-checkhost', urlsplit(c['dashboard_origin']).hostname], check=True, stdout=subprocess.DEVNULL)
        cert_pub = subprocess.check_output(['openssl', 'x509', '-in', str(cert), '-pubkey', '-noout'])
        key_pub = subprocess.check_output(['openssl', 'pkey', '-in', str(key), '-pubout', '-passin', 'pass:'], stderr=subprocess.DEVNULL)
        if cert_pub != key_pub: fail('TLS certificate and key do not match')
    if c['database_mode'] != 'managed':
        result = database.preflight(c, resume=saved_database, installed_url_path='/etc/hakopod/database-url' if saved_database else None)
        print('Existing PostgreSQL preflight passed: ' + result['endpoint'] + '; server ' + result['server_version'])
    print('Linux host preflight passed. DNS, firewall reachability and certificate trust still require operator verification.')

def write(path, content, mode=0o600):
    path = Path(path); no_symlink_ancestors(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temp = path.with_name(path.name + '.new')
    no_symlink_ancestors(temp)
    descriptor = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, mode)
    with os.fdopen(descriptor, 'w') as stream:
        stream.write(content); stream.flush(); os.fsync(stream.fileno())
    os.chmod(temp, mode); os.replace(temp, path)

def verify_database_state(state):
    expected = state.get('database_files', {})
    if not expected or '/etc/hakopod/database-url' not in expected or '/etc/hakopod/secrets/database-url' not in expected:
        fail('Missing saved database state; restore the installation metadata and credentials from backup')
    allowed = {'/etc/hakopod/database-url', '/etc/hakopod/secrets/database-url', '/etc/hakopod/database-ca.pem'}
    for name, checksum in expected.items():
        if name not in allowed: fail('Invalid database state path')
        no_symlink_ancestors(name)
        if digest(regular(name, private=name != '/etc/hakopod/database-ca.pem')) != checksum:
            fail('Saved database credentials or CA changed; restore the matching installation state')


def verify_resume(c, arch, directory):
    current = Path('/opt/hakopod/current')
    if current.is_symlink() and current.resolve().name != c['version']:
        fail('This installation was upgraded; resume would restore an older version. Use maintenance instead.')
    old = read_json(regular('/etc/hakopod/installation.json', True))
    if old.get('fingerprint') != fingerprint(c, arch, artifacts(directory, c, arch)):
        fail('Resume inputs or artifact bytes changed; this installer does not perform upgrades')
    if old.get('schema_version') != 1 or not re.fullmatch(r'[0-9a-f]{32}', old.get('id', '')):
        fail('Invalid installation marker')
    if old.get('secrets_created'): verify_database_state(old)
    return old


def preserve_database(c, state):
    if state.get('secrets_created'):
        verify_database_state(state)
        return
    ca = None
    if c['database_mode'] == 'managed':
        password = regular('/etc/hakopod/secrets/postgres-password', True).read_text().strip()
        uri = 'postgresql://hakopod:' + password + '@10.43.0.20:5432/hakopod?sslmode=disable'
    else:
        connection = database.parse_url(database.read_url_file(c['database_url_file']), c['database_mode'], c['database_ca_file'])
        if connection.ca_file:
            ca = '/etc/hakopod/database-ca.pem'
            pem = database._read_file(connection.ca_file, secret=False, maximum=1024 * 1024)
            try: write(ca, pem.decode('ascii'), 0o644)
            except UnicodeError: fail('Database CA must be a PEM certificate bundle')
        uri = connection.uri(ca_path=ca)
    # The root copy is needed for resume checks; the separate runtime copy is
    # readable only by the API service account after the installer assigns it.
    paths = ['/etc/hakopod/database-url', '/etc/hakopod/secrets/database-url']
    for path in paths: write(path, uri + '\n')
    if ca: paths.append(ca)
    state['database_files'] = {path: digest(path) for path in paths}


def prepare(c, arch, directory, resume):
    verified = artifacts(directory, c, arch)
    fp = fingerprint(c, arch, verified)
    marker = Path('/etc/hakopod/installation.json')
    if marker.exists():
        old = verify_resume(c, arch, directory)
        installation = old['id']
    else:
        if resume: fail('Missing resume marker')
        installation = secrets.token_hex(16)
        for root in ROOTS: Path(root).mkdir(mode=0o711)
        write(marker, json.dumps(dict(schema_version=1, id=installation, fingerprint=fp, completed=False)) + '\n')
    for root in ROOTS: os.chmod(root, 0o711)
    saved_config = dict(c, oauth=oauth.canonical(c.get('oauth', {})))
    write('/etc/hakopod/config.json', json.dumps(saved_config, indent=2) + '\n')
    secret_dir = Path('/etc/hakopod/secrets'); secret_dir.mkdir(mode=0o711, exist_ok=True); secret_dir.chmod(0o711)
    names = ['setup-token', 'auth-encryption-key', 'session-secret']
    if c['database_mode'] == 'managed': names.append('postgres-password')
    for name in names:
        path = secret_dir / name
        if path.exists():
            regular(path, True)
            if not re.fullmatch(r'[0-9a-f]{64}\n?', path.read_text()): fail('Invalid preserved secret file: ' + name)
        else:
            if resume and old.get('secrets_created'): fail('Missing preserved secret; restore from backup: ' + name)
            write(path, secrets.token_hex(32) + '\n')
    oauth.preserve(c.get('oauth', {}), Path('/etc/hakopod'))
    state = read_json(marker)
    preserve_database(c, state)
    state['secrets_created'] = True
    write(marker, json.dumps(state) + '\n')
    if c['database_mode'] == 'managed': Path('/var/lib/hakopod/postgres').mkdir(mode=0o700, exist_ok=True)
    print(installation)

def owned(path, installation):
    value = read_json(path)
    items = value.get('items', [value])
    for item in items:
        if item.get('metadata', {}).get('labels', {}).get(LABEL) != installation:
            fail('Refusing unrelated Kubernetes object: ' + item.get('kind', '?') + '/' + item.get('metadata', {}).get('name', '?'))

def namespace_manifest(name, installation):
    if not re.fullmatch(r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?', name or ''):
        fail('Invalid namespace name')
    if not re.fullmatch(r'[0-9a-f]{32}', installation or ''):
        fail('Invalid installation id')
    return {'apiVersion': 'v1', 'kind': 'Namespace', 'metadata': {
        'name': name, 'labels': {LABEL: installation, 'app.kubernetes.io/managed-by': 'hakopod'}}}

def render(c, arch, installation, out):
    """Render root-private files; secret bodies never appear on command lines."""
    if not re.fullmatch(r'[0-9a-f]{32}', installation): fail('Invalid installation id')
    out.mkdir(mode=0o700, parents=True, exist_ok=True)
    def emit(name, value): write(out / name, value)
    def obj(kind, name, namespace=None, **fields):
        metadata = dict(name=name, labels={LABEL: installation, 'app.kubernetes.io/managed-by': 'hakopod'})
        if namespace: metadata['namespace'] = namespace
        api = {'Deployment': 'apps/v1', 'NetworkPolicy': 'networking.k8s.io/v1',
               'ClusterIssuer': 'cert-manager.io/v1', 'Certificate': 'cert-manager.io/v1'}.get(kind, 'v1')
        return dict(apiVersion=api, kind=kind, metadata=metadata, **fields)
    # JSON is also valid YAML, and avoids interpolated YAML scalar parsing.
    emit('k3s.yaml', json.dumps({
        'data-dir': '/var/lib/hakopod/k3s', 'write-kubeconfig': '/etc/hakopod/admin-kubeconfig',
        'write-kubeconfig-mode': '0400', 'node-name': c['node_name'], 'node-ip': c['node_ip'],
        'advertise-address': c['node_ip'], 'tls-san': [c['supervisor_host']],
        'node-label': [LABEL + '=' + installation],
        'secrets-encryption': True, 'disable': ['traefik', 'servicelb', 'local-storage'],
        'flannel-backend': 'vxlan', 'cluster-cidr': '10.42.0.0/16', 'service-cidr': '10.43.0.0/16',
        'kubelet-arg': ['max-pods=' + str(c['max_pods']), 'container-log-max-size=20Mi', 'container-log-max-files=3'],
        'kube-apiserver-arg': ['max-requests-inflight=100', 'max-mutating-requests-inflight=50', 'event-ttl=1h'],
    }, indent=2) + '\n')
    emit('haproxy.json', json.dumps({'kubernetes-ingress': {'controller': {
        'nodeSelector': {'kubernetes.io/hostname': c['node_name']},
        'podLabels': {LABEL: installation},
        'strategy': {'type': 'Recreate'},
        'deployment': {'useHostPort': True, 'useHostNetwork': False,
                       'hostPorts': {'http': 80, 'https': 443, 'stat': 0}},
        'service': {'type': 'ClusterIP', 'nodePorts': {'http': None, 'https': None}, 'tcpPorts': [{'name': 'tcp-' + str(port), 'port': port, 'targetPort': port} for port in c['public_tcp_ports']]},
    }}}, indent=2) + '\n')
    session_secret = regular('/etc/hakopod/secrets/session-secret', True).read_text().strip()
    if c['database_mode'] == 'managed':
        ns = 'hakopod-system'; selector = {'app': 'hakopod-postgres'}
        password = regular('/etc/hakopod/secrets/postgres-password', True).read_text().strip()
        pg = [obj('Namespace', ns), obj('Secret', 'postgres', ns, type='Opaque',
            data={'password': base64.b64encode(password.encode()).decode()}),
            obj('PersistentVolume', 'hakopod-postgres', spec={
                'capacity': {'storage': '20Gi'}, 'volumeMode': 'Filesystem', 'accessModes': ['ReadWriteOnce'],
                'persistentVolumeReclaimPolicy': 'Retain', 'storageClassName': '',
                'claimRef': {'namespace': ns, 'name': 'postgres'},
                'local': {'path': '/var/lib/hakopod/postgres'},
                'nodeAffinity': {'required': {'nodeSelectorTerms': [{'matchExpressions': [{
                    'key': 'kubernetes.io/hostname', 'operator': 'In', 'values': [c['node_name']]}]}]}}}),
            obj('PersistentVolumeClaim', 'postgres', ns, spec={'accessModes': ['ReadWriteOnce'],
                'storageClassName': '', 'volumeName': 'hakopod-postgres', 'resources': {'requests': {'storage': '20Gi'}}}),
            obj('Service', 'postgres', ns, spec={'clusterIP': '10.43.0.20', 'selector': selector,
                'ports': [{'port': 5432, 'targetPort': 5432, 'protocol': 'TCP'}]}),
            obj('NetworkPolicy', 'postgres-private', ns, spec={'podSelector': {'matchLabels': selector},
                'policyTypes': ['Ingress', 'Egress'], 'ingress': [{'from': [{'ipBlock': {'cidr': c['node_ip'] + '/32'}}],
                    'ports': [{'port': 5432, 'protocol': 'TCP'}]}], 'egress': []}),
            obj('Deployment', 'postgres', ns, spec={'replicas': 1, 'strategy': {'type': 'Recreate'},
                'selector': {'matchLabels': selector}, 'template': {
                    'metadata': {'labels': {**selector, LABEL: installation}}, 'spec': {
                        'automountServiceAccountToken': False,
                        'nodeSelector': {'kubernetes.io/hostname': c['node_name']},
                        'securityContext': {'runAsUser': 70, 'runAsGroup': 70, 'fsGroup': 70, 'runAsNonRoot': True,
                            'seccompProfile': {'type': 'RuntimeDefault'}},
                        'terminationGracePeriodSeconds': 60,
                        'containers': [{'name': 'postgres', 'image': PINS['postgres'],
                            'args': ['-c', 'shared_buffers=32MB', '-c', 'max_connections=30', '-c', 'work_mem=2MB',
                                '-c', 'maintenance_work_mem=32MB', '-c', 'wal_buffers=4MB', '-c', 'password_encryption=scram-sha-256',
                                '-c', 'log_statement=none', '-c', 'log_min_error_statement=panic'],
                            'securityContext': {'allowPrivilegeEscalation': False, 'capabilities': {'drop': ['ALL']}},
                            'env': [{'name': 'POSTGRES_USER', 'value': 'hakopod'}, {'name': 'POSTGRES_DB', 'value': 'hakopod'},
                                {'name': 'PGDATA', 'value': '/var/lib/postgresql/data/pgdata'},
                                {'name': 'POSTGRES_PASSWORD', 'valueFrom': {'secretKeyRef': {'name': 'postgres', 'key': 'password'}}},
                                {'name': 'POSTGRES_INITDB_ARGS', 'value': '--auth-host=scram-sha-256 --auth-local=trust'}],
                            'ports': [{'containerPort': 5432}],
                            'resources': {'requests': {'cpu': '50m', 'memory': '96Mi'},
                                'limits': {'cpu': '500m', 'memory': str(c['postgres_memory_mib']) + 'Mi'}},
                            'startupProbe': {'exec': {'command': ['pg_isready', '-U', 'hakopod']}, 'periodSeconds': 3, 'failureThreshold': 40},
                            'readinessProbe': {'exec': {'command': ['pg_isready', '-U', 'hakopod']}, 'periodSeconds': 5},
                            'volumeMounts': [{'name': 'data', 'mountPath': '/var/lib/postgresql/data'}]}],
                        'volumes': [{'name': 'data', 'persistentVolumeClaim': {'claimName': 'postgres'}}]}}})]
        emit('postgres.json', json.dumps({'apiVersion': 'v1', 'kind': 'List', 'items': pg}, indent=2) + '\n')
    if c['acme'] != 'off':
        endpoint = 'https://acme-staging-v02.api.letsencrypt.org/directory' if c['acme'] == 'staging' else 'https://acme-v02.api.letsencrypt.org/directory'
        emit('issuer.json', json.dumps(obj('ClusterIssuer', 'hakopod-acme', spec={'acme': {
            'email': c['acme_email'], 'server': endpoint, 'privateKeySecretRef': {'name': 'hakopod-acme-account'},
            'solvers': [{'http01': {'ingress': {'ingressClassName': 'haproxy'}}}]
        }}), indent=2) + '\n')
    if c['dashboard_certificate'] == 'letsencrypt':
        emit('dashboard-issuer.json', json.dumps(obj('ClusterIssuer', 'hakopod-dashboard-acme', spec={'acme': {
            'email': c['acme_email'], 'server': 'https://acme-v02.api.letsencrypt.org/directory',
            'privateKeySecretRef': {'name': 'hakopod-dashboard-acme-account'},
            'solvers': [{'http01': {'ingress': {'ingressClassName': 'haproxy'}}}]
        }})) + '\n')
        emit('dashboard-certificate.json', json.dumps(obj('Certificate', 'hakopod-dashboard', 'hakopod-system', spec={
            'secretName': 'hakopod-dashboard-tls', 'secretTemplate': {'labels': {LABEL: installation}},
            'dnsNames': [urlsplit(c['dashboard_origin']).hostname],
            'issuerRef': {'name': 'hakopod-dashboard-acme', 'kind': 'ClusterIssuer'},
            'duration': '2160h', 'renewBefore': '720h',
            'privateKey': {'rotationPolicy': 'Always', 'algorithm': 'RSA', 'size': 2048}
        })) + '\n')
    def environment(values):
        # Inputs were strictly validated; quote anyway for systemd EnvironmentFile.
        return ''.join(key + '=' + json.dumps(str(value)) + '\n' for key, value in values.items())
    emit('api.env', environment({
        'GOMEMLIMIT': '192MiB', 'GOMAXPROCS': '2',
        'HAKOPOD_DATABASE_URL_FILE': '/etc/hakopod/secrets/database-url',
        'HAKOPOD_KUBECONFIG': '/etc/hakopod/api-kubeconfig',
        'HAKOPOD_APP_DOMAIN': c['app_domain'], 'HAKOPOD_INGRESS_CLASS': 'haproxy',
        'HAKOPOD_DEPLOYMENT_MODE': c['deployment_mode'],
        'HAKOPOD_PUBLIC_TCP_PORTS': ','.join(map(str, c['public_tcp_ports'])),
        'HAKOPOD_PUBLIC_PORT': '80', 'HAKOPOD_PUBLIC_HTTPS_PORT': '443',
        'HAKOPOD_K3S_SUPERVISOR_URL': 'https://' + c['supervisor_host'] + ':6443',
        'HAKOPOD_SERVERLESS_ADDRESS': c['node_ip'] + ':8082',
        'HAKOPOD_LISTEN': '127.0.0.1:8080', 'HAKOPOD_WEB_ORIGIN': c['dashboard_origin'],
        'HAKOPOD_SETUP_SECRET_FILE': '/etc/hakopod/secrets/setup-token',
        'HAKOPOD_AUTH_ENCRYPTION_KEY_FILE': '/etc/hakopod/secrets/auth-encryption-key',

        'HAKOPOD_MANAGED_POSTGRES': str(c['database_mode'] == 'managed').lower(),
        'HAKOPOD_BACKUP_STATE_DIR': '/var/lib/hakopod/backups',
        'HAKOPOD_TLS_ISSUER': 'hakopod-acme' if c['acme'] != 'off' else '',
    }))
    dashboard_env = dict(NODE_ENV='production', HOST='127.0.0.1' if c['dashboard_mode'] == 'ssh' else c['node_ip'],
        PORT=c['dashboard_port'], HAKOPOD_API_URL='http://127.0.0.1:8080',
        HAKOPOD_WEB_ORIGIN=c['dashboard_origin'], HAKOPOD_SESSION_SECRET=session_secret)
    if c['dashboard_mode'] == 'https':
        cert, key = dashboard_tls_paths(c)
        dashboard_env.update(HAKOPOD_DASHBOARD_TLS_CERT=str(cert), HAKOPOD_DASHBOARD_TLS_KEY=str(key))
    emit('dashboard.env', environment(dashboard_env))
    common = f'# Hakopod installation {installation}\n'
    if c['dashboard_certificate'] == 'letsencrypt':
        emit('hakopod-dashboard-certificate.service', common + '''[Unit]
Description=Refresh the Hakopod dashboard certificate from cert-manager
After=network-online.target hakopod-k3s.service
Wants=network-online.target

[Service]
Type=oneshot
User=root
ExecStart=/usr/bin/python3 /opt/hakopod/maintenance/dashboard_certificate.py
Environment=GOMEMLIMIT=64MiB GOMAXPROCS=2
UMask=0077
TimeoutStartSec=90
MemoryMax=128M
CPUQuota=50%
TasksMax=64
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=/etc/hakopod/dashboard-tls
'''.replace('ProtectSystem=strict\n', 'ProtectSystem=strict\n' + LOCK_DIRECTORY))
        emit('hakopod-dashboard-certificate.timer', common + '''[Unit]
Description=Check for renewed Hakopod dashboard certificates

[Timer]
OnBootSec=3min
OnUnitActiveSec=6h
RandomizedDelaySec=5min
Unit=hakopod-dashboard-certificate.service

[Install]
WantedBy=timers.target
''')
    emit('hakopod-k3s.service', common + f'''[Unit]
Description=Hakopod dedicated K3s server
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=notify
ExecStart=/opt/hakopod/tools/k3s server --config /etc/hakopod/k3s.yaml
ExecStartPre=/sbin/modprobe br_netfilter
ExecStartPre=/sbin/modprobe overlay
Environment=GOMEMLIMIT={min(1536, c['k3s_memory_mib'] * 3 // 4)}MiB GOMAXPROCS=2
Delegate=yes
KillMode=process
Restart=on-failure
RestartSec=5
TimeoutStartSec=300
TimeoutStopSec=60
LimitNOFILE=1048576
TasksMax=4096
MemoryAccounting=yes
MemoryMax={c['k3s_memory_mib']}M
CPUAccounting=yes
CPUQuota=200%

[Install]
WantedBy=multi-user.target
''')
    for name, memory, command in (
        ('api', c['api_memory_mib'], '/opt/hakopod/current/hakopod-server'),
        ('dashboard', c['dashboard_memory_mib'], '/opt/hakopod/tools/node/bin/node --max-old-space-size=192 /opt/hakopod/current/dashboard/serve.mjs')):
        emit('hakopod-' + name + '.service', common + f'''[Unit]
Description=Hakopod {name}
After=network-online.target hakopod-k3s.service
Wants=network-online.target hakopod-k3s.service
StartLimitIntervalSec=0

[Service]
Type=simple
User=hakopod-{name}
Group=hakopod-{name}
WorkingDirectory=/opt/hakopod/current
EnvironmentFile=/etc/hakopod/{name}.env
{'EnvironmentFile=-/etc/hakopod/oauth.env' if name == 'api' else ''}
ExecStart={command}
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
{'ReadWritePaths=' + API_RW if name == 'api' else ''}
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
CapabilityBoundingSet=
LockPersonality=yes
LimitNOFILE=4096
TasksMax=128
MemoryAccounting=yes
MemoryMax={memory}M
CPUQuota=100%

[Install]
WantedBy=multi-user.target
''')

def checked(args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)

def historic_logs(run=checked, dry_run=False):
    # run must add check=True itself (both checked() and maintenance.command() do); never pass it here.
    """Idempotently let hakopod-api read pod logs and keep masked history. Call only after K3s is ready."""
    acl = 'u:hakopod-api:rX'
    steps = [['setfacl', '-m', acl, str(PODS_DIR)], ['setfacl', '-d', '-m', acl, str(PODS_DIR)],
             ['setfacl', '-R', '-m', acl, str(PODS_DIR)],
             # Existing pod directories also need the default ACL so rotated files inherit it.
             ['setfacl', '-R', '-d', '-m', acl, str(PODS_DIR)]]
    if dry_run:
        print(f'Would ensure {PODS_DIR} (root:root 0755), run: ' + '; '.join(' '.join(s) for s in steps))
        print(f'Would add o+x to {LOG_DIR} if missing, and ensure {APP_LOGS} (hakopod-api:hakopod-api 0700)')
        return
    try:
        PODS_DIR.mkdir(mode=0o755, parents=True, exist_ok=True); os.chown(PODS_DIR, 0, 0); os.chmod(PODS_DIR, 0o755)
        mode = LOG_DIR.stat().st_mode
        if not mode & 0o001: os.chmod(LOG_DIR, (mode & 0o7777) | 0o001)
        for step in steps: run(step, timeout=300)
        user = pwd.getpwnam('hakopod-api')
        APP_LOGS.mkdir(mode=0o700, exist_ok=True); os.chown(APP_LOGS, user.pw_uid, user.pw_gid); os.chmod(APP_LOGS, 0o700)
    except (OSError, KeyError, subprocess.SubprocessError) as error:
        fail('Could not set up historic log access (' + str(error) + '). Check that the acl package is installed and /var/log is on a filesystem with ACLs, then resume.')

def prompt_node_reports(directory=Path('/var/lib/hakopod/k3s/agent/etc/kubelet.conf.d')):
    """Let K3s apply network rules within half a minute of its start.

    K3s waits for a node report that is newer than its own start. The kubelet
    sends one at once, often just too early, and the next after up to 5 minutes.
    Until then no NetworkPolicy is enforced. K3s reads this file at its next
    start; it is NOT restarted here. A failure, such as a data directory behind a
    symlink, must not stop an upgrade: runner jobs wait for their rules anyway.
    """
    if not directory.parent.is_dir(): return
    try:
        directory.mkdir(mode=0o700, exist_ok=True)
        write(directory / '10-hakopod.conf', json.dumps({'apiVersion': 'kubelet.config.k8s.io/v1beta1',
            'kind': 'KubeletConfiguration', 'nodeStatusReportFrequency': '10s'}) + '\n')
    except (OSError, ValueError) as error:
        print('Could not shorten the node report interval (' + str(error) + '). See "Network rules after a restart" in docs/cockpit.md.', file=sys.stderr)

def upgrade_historic_logs(run=checked, unit=Path('/etc/systemd/system/hakopod-api.service'), k3s=Path('/etc/hakopod/k3s.yaml')):
    """Apply the historic-log changes to an existing installation. K3s is NOT restarted."""
    if not shutil.which('setfacl'):
        env = dict(os.environ, DEBIAN_FRONTEND='noninteractive')
        run(['apt-get', '-o', 'DPkg::Lock::Timeout=120', 'install', '-y', '--no-install-recommends', 'acl'], env=env, timeout=1200)
    historic_logs(run)
    text = unit.read_text()
    if 'ReadWritePaths=/var/lib/hakopod/backups\n' in text:
        write(unit, text.replace('ReadWritePaths=/var/lib/hakopod/backups\n', 'ReadWritePaths=' + API_RW + '\n'), 0o644)
    # Takes effect at the next K3s restart (reboot or maintenance window), never forced here.
    if k3s.is_file() and 'container-log-max-size=10Mi' in k3s.read_text():
        write(k3s, k3s.read_text().replace('container-log-max-size=10Mi', 'container-log-max-size=20Mi'))
    run(['systemctl', 'daemon-reload'], timeout=60)

def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('action', choices=('plan', 'config', 'platform-preflight', 'preflight', 'prepare', 'render', 'unpack', 'pin', 'owned', 'namespace', 'complete', 'historic-logs'))
    p.add_argument('--config'); p.add_argument('--arch'); p.add_argument('--artifact-dir'); p.add_argument('--resume', action='store_true')
    p.add_argument('--source'); p.add_argument('--destination'); p.add_argument('--root'); p.add_argument('--name'); p.add_argument('--id')
    a = p.parse_args()
    if a.action == 'unpack': return unpack(a.source, a.destination, a.root)
    if a.action == 'pin':
        pin = PINS[a.name][architecture(a.arch)]; print(pin['url'] + '\t' + pin['sha256']); return
    if a.action == 'owned': return owned(a.source, a.id)
    if a.action == 'namespace': print(json.dumps(namespace_manifest(a.name, a.id))); return
    if a.action == 'complete':
        marker = read_json('/etc/hakopod/installation.json'); marker['completed'] = True
        write('/etc/hakopod/installation.json', json.dumps(marker) + '\n'); return
    if a.action == 'historic-logs':
        prompt_node_reports()
        return historic_logs()
    c = config(a.config); arch = architecture(a.arch)
    if a.action == 'config':
        for key, value in c.items(): print(key + '\t' + (str(value).lower() if isinstance(value, bool) else str(value)))
    elif a.action == 'plan': plan(c, arch, a.artifact_dir)
    elif a.action == 'platform-preflight': platform_preflight(c, arch)
    elif a.action == 'preflight': preflight(c, arch, a.resume, a.artifact_dir)
    elif a.action == 'prepare': prepare(c, arch, a.artifact_dir, a.resume)
    elif a.action == 'render': render(c, arch, a.id, Path(a.destination))


if __name__ == '__main__':
    try: main()
    except (ValueError, OSError, KeyError, subprocess.CalledProcessError, tarfile.TarError) as error:
        print('Installer: ' + str(error), file=sys.stderr); sys.exit(1)
