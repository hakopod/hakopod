#!/usr/bin/env python3
"""Setup page for a new server. It collects the installer's answers in a browser and
runs scripts/install.sh from the same verified kit. Python standard library only."""
import argparse
from collections import deque
import contextlib
import hashlib
import hmac
import importlib.util
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import select
import shutil
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
from http import HTTPStatus
from http.cookies import CookieError, SimpleCookie
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

HERE = Path(__file__).resolve().parent


def module(name):
    spec = importlib.util.spec_from_file_location('web_' + name, HERE / (name + '.py'))
    value = importlib.util.module_from_spec(spec); spec.loader.exec_module(value)
    return value


host, prerequisites = module('host'), module('prerequisites')
oauth, database = host.oauth, host.database

ETC = Path('/etc/hakopod')
TERMINAL = 'curl -fsSL https://hakopod.com/scripts/installer.sh | sudo sh -s -- --terminal'
STOP = "sudo pkill -f 'installer/web[.]py'"  # the brackets keep sudo itself from matching
UPGRADE = 'curl -fsSL https://hakopod.com/scripts/installer.sh | sudo sh -s -- --upgrade'
FILES = {'/': ('index.html', 'text/html; charset=utf-8'), '/app.js': ('app.js', 'text/javascript; charset=utf-8'),
         '/app.css': ('app.css', 'text/css; charset=utf-8'), '/favicon.svg': ('favicon.svg', 'image/svg+xml')}
HEADERS = {'Cache-Control': 'no-store', 'X-Content-Type-Options': 'nosniff', 'X-Frame-Options': 'DENY',
           'Referrer-Policy': 'no-referrer', 'Cross-Origin-Opener-Policy': 'same-origin',
           'Cross-Origin-Resource-Policy': 'same-origin',
           'Content-Security-Policy': "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; "
                                      "connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"}
COOKIE = '__Host-hakopod_setup'
IDLE = 30 * 60           # seconds without a signed-in request before the installation starts
FAILED_IDLE = 60 * 60    # time to repair DNS or a firewall after a failure
AFTER_SUCCESS = 15 * 60
MAX_BODY = 64 * 1024
MAX_CONNECTIONS, MAX_PER_ADDRESS, LOCAL_PLACES = 32, 12, 8  # the last places are for SSH tunnels
REQUEST_SECONDS = 15
WRONG_CODES, LOCK_SECONDS = 5, 5 * 60
LOG_LINES = 2000
STOPS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
NO_ADDRESS = 'This server has no IPv4 address. Hakopod needs one'

# The identifiers match the `step` lines of scripts/install.sh.
STEPS = (('check', 'Check the server and add missing packages'), ('download', 'Download and verify components'),
         ('files', 'Put Hakopod in place'), ('kubernetes', 'Start Kubernetes (K3s)'),
         ('database', 'Start the database'), ('routing', 'Set up web traffic'),
         ('certificates', 'Set up certificates'), ('storage', 'Set up application storage'),
         ('start', 'Start Hakopod and check that it answers'))

# host.py, oauth.py and database.py decide what is valid. This only says, in plain words,
# which field a refusal belongs to and what to do about it.
FIELD_HELP = (
    (r'app_domain', 'app_domain', 'Enter a domain you own, such as apps.example.com. Leave out https:// and any path.'),
    (r'separate origin', 'dashboard_host', 'The dashboard needs a name outside the application domain. If applications use apps.example.com, use for example hakopod.example.com.'),
    (r'origin|dashboard DNS hostname', 'dashboard_host', 'Enter only a host name, such as hakopod.example.com.'),
    (r'acme_email', 'acme_email', "Enter an email address. Let's Encrypt asks for one."),
    (r'node_ip', 'node_ip', ''),
    (r'node_name', 'node_name', 'Use at most 63 lower-case letters, digits and hyphens, such as hakopod-server.'),
    (r'public_tcp_ports', 'public_tcp_ports', 'Enter each port once, separated by commas. Ports that Hakopod or the server uses, such as 22, 80, 443 and 8443, are not possible.'),
    (r'database_ca_file|[Dd]atabase CA|[Dd]atabase input', 'database_ca_file', ''),
    (r'[Dd]atabase|PostgreSQL', 'database_url', ''),
)
FIXES = (
    (r'Supported host OS|systemd host', 'Use a fresh server with Ubuntu 24.04 or 26.04, or Debian 12 or 13.'),
    (r'Disable swap', 'Run "sudo swapoff -a" and remove the swap line from /etc/fstab, so that it stays off after a restart. Then check again.'),
    (r'MiB RAM', 'Use a server with more memory, or lower the memory limits under Advanced settings.'),
    (r'free disk', 'Free some space or use a larger disk. Then check again.'),
    (r'Port ?\d+ is already in use', 'Hakopod needs this port. Run "sudo ss -ltnp" to see which program uses it, and stop that program for good. Then check again.'),
    (r'unowned installation path|Existing Kubernetes|existing service', 'Hakopod needs a fresh server of its own. Use another server.'),
    (r'Existing route overlaps', "The server's network uses addresses that Hakopod needs: 10.42.0.0/16 or 10.43.0.0/16. Use a server in another private network."),
    (r'dashboard certificate or its key|TLS certificate|TLS file|non-symlink file|Secret file', 'Check the two certificate files: they must exist on this server, belong together, cover the dashboard address and be valid for at least one more day. The key file needs mode 0600.'),
    (r'node_ip is not assigned', 'Choose an address that belongs to this server.'),
    (r'PostgreSQL|[Dd]atabase', 'Correct the database settings under Advanced settings, or repair the database. Then check again.'),
    (r'Dashboard certificate is not ready|clusterissuer', "Check that the DNS records point to this server and that port 80 is open to the internet. Then retry."),
    (r'timed out waiting', 'A part of Hakopod did not start in time. The server may be slow or unable to download images. Check that it can reach the internet, then retry.'),
    (r'checksum mismatch|curl:|resolve host', 'Check that the server can reach the internet. Then retry.'),
    (r'apt-get|dpkg', 'Another program may be updating packages, or the server cannot reach its package sources. Wait a few minutes, then retry.'),
    (r'Another Hakopod installer', 'Wait until the other installation ends. Then retry.'),
)


def say(text=''):
    """Print without failing after the terminal or SSH session has gone."""
    try: os.write(1, (text + '\n').encode())
    except OSError: pass


def public(address):
    try: return ipaddress.ip_address(address).is_global
    except ValueError: return False


def client(address):
    """Who counts as one client: an IPv6 network, an IPv4 address, or this server itself."""
    try: parsed = ipaddress.ip_address(address.split('%')[0])
    except ValueError: return address
    parsed = getattr(parsed, 'ipv4_mapped', None) or parsed
    if parsed.is_loopback: return 'local'
    return str(parsed if parsed.version == 4 else ipaddress.ip_network((int(parsed), 64), strict=False))


class Problem(ValueError):
    def __init__(self, message, field='', status=HTTPStatus.BAD_REQUEST, retry_after=0):
        super().__init__(message)
        self.field, self.status, self.retry_after = field, status, retry_after


def advice(message, step=''):
    # Only a timeout means something else in one step: certificates also wait for DNS.
    if step == 'certificates' and 'timed out' in message: message = 'Dashboard certificate is not ready'
    return next((fix for pattern, fix in FIXES if re.search(pattern, message)), '')


def field_problem(error):
    """Attach a refusal by the existing validators to the field that caused it."""
    message = str(error)
    key = message.split(' ', 1)[0]
    if key in set(host.DEFAULTS) - {'dashboard_origin', 'database_url_file'} and not any(pattern == key and text for pattern, _, text in FIELD_HELP):
        return Problem('Enter a whole number.' if 'wrong value type' in message else 'This value ' + message[len(key) + 1:], key)
    for pattern, field, text in FIELD_HELP:
        if re.search(pattern, message): return Problem(text or message, field)
    return Problem(message)


def tool(*arguments, timeout=120):
    """Run one of the kit's own Python tools and return its exit status and output lines."""
    try:
        result = subprocess.run([sys.executable, '-E', '-s', str(HERE / arguments[0]), *arguments[1:]], stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors='replace', timeout=timeout)
    except subprocess.TimeoutExpired:
        return 1, ['The check took longer than ' + str(timeout) + ' seconds']
    return result.returncode, result.stdout.splitlines()


def reason(lines, code=1):
    """The installer's own last refusal, without its prefix."""
    if any("'openssl'" in line for line in lines[-1:]): return 'The dashboard certificate or its key is not usable'
    prefix = re.compile(r'^Installer(?: prerequisites)?: ')
    for line in reversed(lines):
        if prefix.match(line): return prefix.sub('', line)
    return next((re.sub(r'^[Ee]rror: ', '', line) for line in reversed(lines) if line.strip()), 'The installer stopped with exit status ' + str(code))


def addresses():
    """This server's own IPv4 addresses, the one used for outgoing traffic first."""
    def query(*arguments):
        try: return json.loads(subprocess.check_output(['ip', '-j', *arguments], text=True, timeout=10, stderr=subprocess.DEVNULL))
        except (OSError, ValueError, subprocess.SubprocessError): return []
    found = [route['prefsrc'] for route in query('-4', 'route', 'get', '1.1.1.1') if route.get('prefsrc')]
    for link in query('-4', 'address', 'show', 'scope', 'global'):
        if re.match(r'docker|br-|veth|cni|flannel|virbr', link.get('ifname', '')): continue
        found += [entry['local'] for entry in link.get('addr_info', []) if entry.get('local')]
    return list(dict.fromkeys(found))[:8]


def network(config, web_port):
    """The DNS records and firewall ports this configuration needs."""
    target = config['node_ip'] if public(config['node_ip']) else "This server's public IP address"
    dns = [{'name': '*.' + config['app_domain'], 'type': 'A', 'value': target}]
    ports = [{'port': '80, 443', 'source': 'Everyone', 'use': 'Applications and certificates'}]
    if config['dashboard_mode'] == 'https':
        dns.append({'name': urlsplit(config['dashboard_origin']).hostname, 'type': 'A', 'value': target})
        ports.append({'port': str(config['dashboard_port']), 'source': 'You and your team', 'use': 'Hakopod dashboard'})
    if config['public_tcp_ports']:
        ports.append({'port': ', '.join(map(str, config['public_tcp_ports'])), 'source': 'Everyone', 'use': 'Public TCP services'})
    ports.append({'port': '22', 'source': 'You', 'use': 'SSH'})
    ports.append({'port': '6443', 'source': 'Only servers you add later', 'use': 'Kubernetes. Keep it closed for now'})
    ports.append({'port': str(web_port), 'source': 'You', 'use': 'This setup page. Close it after the installation'})
    return {'dns': dns, 'ports': ports}


class Setup:
    """The one installation this server can run, independent of any browser."""

    def __init__(self, artifacts, arch, version, port, work, server_addresses):
        self.artifacts, self.arch, self.version, self.port = str(artifacts), arch, version, port
        self.work, self.addresses = Path(work), server_addresses
        self.lock, self.reviewing = threading.Lock(), threading.Lock()
        self.new_code(); self.session, self.failures = '', {}
        self.answers, self.saved, self.values, self.review_result = {}, set(), set(), None
        self.log, self.log_start, self.step, self.closing = deque(maxlen=LOG_LINES), 0, '', []
        self.started = self.ended = 0.0; self.touched = time.monotonic()
        self.steps, self.failure, self.interrupted, self.resuming = [], None, False, None
        self.thread, self.held = None, ()
        self.origin = f'https://{server_addresses[0]}:{port}'
        # Words that the installer prints anyway. Hiding one of them would only damage its text.
        self.vocabulary = ''.join(path.read_text() for path in (HERE.parent / 'scripts/install.sh', *(HERE / (name + '.py') for name in ('web', 'host', 'prerequisites'))))
        self.phase = 'form'
        if self.marker():
            self.resuming = host.config(ETC / 'config.json')
            self.phase = 'resume'

    @staticmethod
    def marker():
        path = ETC / 'installation.json'
        return host.read_json(path) if path.exists() else None

    # Access

    def new_code(self):
        self.code = secrets.token_hex(16)

    def unlock(self, code, address, name=''):
        """Exchange the one-time code for a session. A new code replaces the used one."""
        key = client(address)
        code = re.sub(r'[\s-]', '', code).lower() if isinstance(code, str) and len(code) < 200 else ''
        with self.lock:
            now = time.monotonic()
            count, locked = self.failures.get(key, (0, 0))
            if locked > now:
                raise Problem('Too many wrong codes. Wait ' + str(int((locked - now) // 60) + 1) + ' minutes, then try again.',
                              'code', HTTPStatus.TOO_MANY_REQUESTS, int(locked - now) + 1)
            if not hmac.compare_digest(code.encode(), self.code.encode()):
                count += 1
                if len(self.failures) >= 1000: self.failures.pop(next(iter(self.failures)))
                self.failures[key] = (0, now + LOCK_SECONDS) if count >= WRONG_CODES else (count, 0)
                raise Problem('This code is not correct. Copy the newest code from the terminal.', 'code', HTTPStatus.FORBIDDEN)
            self.failures.pop(key, None)
            self.session, self.touched = secrets.token_urlsafe(32), now
            self.new_code()
            say('\nThe setup page was opened from ' + address + '.')
            if name: self.origin = 'https://' + name  # an address that is known to work
            say('To open it in another browser instead, use this new link:\n  ' + self.origin + '/#code=' + self.code)
            return self.session

    def signed_in(self, token):
        valid = bool(self.session) and hmac.compare_digest(token.encode(), self.session.encode())
        if valid: self.touched = time.monotonic()
        return valid

    # Answers

    def suggested_port(self, port):
        return port + 1 if port == self.port else port

    def secret(self, name, value):
        """Keep a secret only in a private file; install.sh receives its path."""
        path = self.work / name
        if value:
            path.unlink(missing_ok=True)
            oauth.private_write(path, value + '\n')
            self.values.add(value); self.saved.add(name)
        return str(path)

    def configuration(self, answers):
        """Turn the form into the installer's JSON configuration, checked by host.config."""
        if not isinstance(answers, dict): raise Problem('Expected a JSON object')
        answers = dict(answers)
        for key in ('app_domain', 'dashboard_host'):
            if isinstance(answers.get(key), str): answers[key] = answers[key].lower()
        plain = set(host.DEFAULTS) - {'schema_version', 'version', 'deployment_mode', 'dashboard_origin', 'database_url_file', 'oauth'}
        unknown = set(answers) - plain - {'dashboard_host', 'database_url', 'oauth'}
        if unknown: raise Problem('Unknown settings: ' + ', '.join(sorted(map(str, unknown)))[:200])
        config = {key: answers[key] for key in plain if key in answers}
        config.update(schema_version=1, version=self.version)
        port = answers.get('dashboard_port', self.suggested_port(3000))
        config['dashboard_port'] = port
        address = answers.get('dashboard_host', '')
        config['dashboard_origin'] = f'https://{address}:{port}' if answers.get('dashboard_mode') == 'https' else f'http://localhost:{port}'
        url, providers = answers.pop('database_url', ''), answers.pop('oauth', {})
        if not isinstance(url, str) or len(url) > database.MAX_URL_BYTES: raise Problem('Enter a PostgreSQL URL', 'database_url')
        if config.get('database_mode', 'managed') != 'managed':
            if not url and 'database-url' not in self.saved: raise Problem('Enter the PostgreSQL URL.', 'database_url')
            config['database_url_file'] = self.secret('database-url', url)
        config['oauth'] = {}
        for provider, entry in (providers if isinstance(providers, dict) else {}).items():
            if provider not in oauth.PROVIDERS or not isinstance(entry, dict): raise Problem('Unknown login provider')
            client, value = entry.get('client_id', ''), entry.get('client_secret', '')
            if not client and not value: continue
            name = provider + '-secret'
            try:
                oauth.credential(client, 'client ID')
            except ValueError as error: raise Problem(str(error), provider + '_id') from None
            try:
                if value or name not in self.saved: oauth.credential(value, 'client secret')
            except ValueError as error: raise Problem(str(error), provider + '_secret') from None
            config['oauth'][provider] = {'client_id': client, 'client_secret_file': self.secret(name, value)}
        path = self.work / 'config.json'
        host.write(path, json.dumps(config))
        try:
            checked = host.config(path)
            database.validate_config(checked, inspect_files=True)
        except ValueError as error: raise field_problem(error) from None
        for key, ports in (('dashboard_port', [checked['dashboard_port']]), ('public_tcp_ports', checked['public_tcp_ports'])):
            if self.port in ports:
                raise Problem(f'This setup page uses port {self.port} until the installation ends. Choose another port, such as {self.port + 1}.', key)
        return checked

    def review(self, answers):
        if not self.reviewing.acquire(blocking=False): raise Problem('A check is already running. Wait a moment.', status=HTTPStatus.CONFLICT)
        try:
            with self.lock:
                if self.phase not in ('form', 'review', 'failed') or self.marker(): raise Problem('The settings cannot change any more.', status=HTTPStatus.CONFLICT)
                # A page must never install anything but the plan it shows.
                self.review_result = None
                self.phase = 'form'
            if isinstance(answers, dict):
                self.answers = {key: value for key, value in answers.items() if key != 'database_url'}
                providers = answers.get('oauth') if isinstance(answers.get('oauth'), dict) else {}
                self.answers['oauth'] = {name: {'client_id': entry.get('client_id', '')} for name, entry in providers.items() if isinstance(entry, dict)}
            config = self.configuration(answers)
            path = str(self.work / 'config.json')
            common = ['--config', path, '--artifact-dir', self.artifacts, '--arch', self.arch]
            result = dict(id=secrets.token_hex(8), plan=[], problems=[], notes=[], **network(config, self.port))
            for command in (['host.py', 'plan', *common], ['prerequisites.py', 'plan', '--config', path]):
                code, lines = tool(*command)
                if code: result['problems'].append(reason(lines, code))
                else: result['plan'] += lines
            for action in ('platform-preflight', 'preflight') if not result['problems'] else ():
                code, lines = tool('host.py', action, *common)
                if not code: continue
                problem = reason(lines, code)
                if re.search(r'Prerequisite package did not provide|Cannot run psql', problem) and prerequisites.missing(config):
                    result['notes'].append('Some checks can only run after the missing packages are added. The installer does that first and stops before it changes anything else if a check fails.')
                else: result['problems'].append(problem)
                break
            result['problems'] = [dict(message=self.redact(text), fix=advice(text)) for text in result['problems']]
            result['plan'] = [self.redact(line) for line in result['plan']]
            with self.lock: self.review_result, self.phase = result, 'review'
        finally: self.reviewing.release()

    # Installation

    def start(self, review_id=None):
        with self.lock:
            if self.interrupted: raise Problem('The setup page is closing.', status=HTTPStatus.CONFLICT)
            unfinished = self.marker() is not None
            if self.phase == 'review':
                if not self.review_result or review_id != self.review_result['id']: raise Problem('The settings have changed. Review them again.', status=HTTPStatus.CONFLICT)
                if self.review_result['problems']: raise Problem('Solve the problems first, then check again.', status=HTTPStatus.CONFLICT)
            elif self.phase not in ('resume', 'failed'): raise Problem('There is nothing to install yet.' if self.phase == 'form' else 'The installation has already started.', status=HTTPStatus.CONFLICT)
            # A failure before the ownership marker leaves nothing to resume.
            saved = ETC / 'config.json'
            path = saved if unfinished and saved.exists() else self.work / 'config.json'
            config = host.config(path)
            skipped = {'database': config['database_mode'] != 'managed', 'storage': not config['storage'],
                       'certificates': config['acme'] == 'off' and config['dashboard_certificate'] != 'letsencrypt'}
            self.steps = [step for step in STEPS if not skipped.get(step[0])]
            self.log_start += len(self.log); self.log.clear()
            self.phase, self.step, self.failure, self.closing = 'installing', '', None, []
            self.started = time.monotonic()
        command = ['bash', str(HERE.parent / 'scripts/install.sh'), '--artifact-dir', self.artifacts, '--arch', self.arch,
                   '--version', self.version, '--config', str(path), '--yes', *(['--resume'] if unfinished else [])]
        self.thread = threading.Thread(target=self.run, args=(command,)); self.thread.start()

    def run(self, command):
        code, path = 1, self.work / 'install.log'
        try:
            path.unlink(missing_ok=True)
            # A file instead of a pipe, and its own session: the installation needs neither this page nor the terminal.
            with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'wb') as output:
                process = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=output, stderr=subprocess.STDOUT, start_new_session=True,
                                           pass_fds=self.held, env=dict(os.environ, HAKOPOD_INSTALL_STEPS='yes'))
            self.follow(path, process)
            code = process.returncode
        except Exception as error:
            self.record('Installer: could not run the installer (' + type(error).__name__ + ')')
        with self.lock:
            self.ended = self.touched = time.monotonic()
            if code == 0:
                self.phase = 'done'
                for name in ('config.json', path.name, *self.saved): (self.work / name).unlink(missing_ok=True)
            else:
                message = reason(list(self.log), code)
                self.failure = dict(message=message, fix=advice(message, self.step), can_edit=self.marker() is None)
                self.phase = 'failed'
        if code == 0: say('\nHakopod is running.\n' + '\n'.join(self.closing) + '\nThe setup page closes in ' + str(AFTER_SUCCESS // 60) + ' minutes. Then close port ' + str(self.port) + ' in your firewall.')
        else: say('\nThe installation stopped: ' + self.failure['message'] + '\nThe setup page shows what to do and can retry.')

    def follow(self, path, process):
        with path.open('rb') as source:
            line, ended = b'', False
            while not ended:
                ended = process.poll() is not None  # asked first, so that the last lines are read below
                for part in iter(lambda: source.readline(65536), b''):
                    line += part
                    if line.endswith(b'\n') or len(line) >= 65536: self.record(line.decode(errors='replace')); line = b''
                if not ended: time.sleep(0.2)
            if line: self.record(line.decode(errors='replace'))

    def record(self, line):
        line = line.rstrip('\r\n').rsplit('\r', 1)[-1]
        line = re.sub(r'\x1b\[[0-9;?]*[A-Za-z]|[\x00-\x08\x0b-\x1f\x7f]', '', line)
        marker = re.fullmatch(r'@step ([a-z]+)', line)
        if marker:
            with self.lock: self.step = marker[1]
            label = next(((index, text) for index, (name, text) in enumerate(self.steps, 1) if name == marker[1]), None)
            if label: say(f'Step {label[0]} of {len(self.steps)}: {label[1]}')
            return
        line = self.redact(line)[:1000]
        with self.lock:
            if self.step == 'finish':
                if line.strip(): self.closing.append(line)
            if len(self.log) == LOG_LINES: self.log_start += 1
            self.log.append(line)

    def redact(self, text):
        """Remove every secret this installation knows, wherever a tool printed it."""
        known = self.values | {self.code, self.session}
        directory = ETC / 'secrets'
        try: known.update(path.read_text(errors='replace').strip() for path in directory.iterdir() if path.is_file() and path.stat().st_size <= 65536)
        except OSError: pass
        urls = {value for value in known if '://' in value}
        passwords = {match[1] for match in (re.search(r'://[^/@]*?:([^@]*)@', url) for url in urls) if match}
        passwords |= {database.unquote(value) for value in passwords}
        for url in urls: text = text.replace(url, '[hidden]')
        for value in passwords: text = text.replace(':' + value + '@', ':[hidden]@')
        text = re.sub(r'(postgres(?:ql)?://)\S+', r'\1[hidden]', text)
        # A password such as "hakopod" is also an ordinary word here; alone it tells nobody that it is the password.
        ordinary = self.vocabulary + json.dumps([self.answers, self.resuming])
        for value in sorted((known - urls | passwords) - {''}, key=len, reverse=True):
            if value not in ordinary: text = text.replace(value, '[hidden]')
        # Last, because it could cut a value with a space in two.
        return re.sub(r'''(?i)(password["']?\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)''', r'\1[hidden]', text)

    # What the page shows

    def state(self, after=0):
        with self.lock:
            now = time.monotonic()
            value = {'phase': self.phase, 'port': self.port, 'version': self.version}
            if self.phase in ('form', 'review') or self.failure and self.failure['can_edit']:
                value.update(addresses=self.addresses, answers=self.answers, saved=sorted(self.saved), review=self.review_result,
                             defaults={key: item for key, item in host.DEFAULTS.items() if key not in ('version', 'schema_version', 'oauth')},
                             ports={'ssh': self.suggested_port(3000), 'https': self.suggested_port(8443)})
            if self.phase == 'resume':
                value['resume'] = {'domain': self.resuming['app_domain'], 'dashboard': self.resuming['dashboard_origin'], 'version': self.resuming['version']}
            if self.phase in ('installing', 'failed', 'done'):
                names = [name for name, _ in self.steps]
                current = len(names) if self.phase == 'done' or self.step == 'finish' else names.index(self.step) if self.step in names else 0
                value['steps'] = [dict(label=label, state='done' if index < current else 'waiting' if index > current else 'failed' if self.phase == 'failed' else 'running')
                                  for index, (_, label) in enumerate(self.steps)]
                value['elapsed'] = int((now if self.phase == 'installing' else self.ended) - self.started)
                first = max(after, self.log_start) if after <= self.log_start + len(self.log) else self.log_start
                value['log'] = {'first': first, 'next': self.log_start + len(self.log), 'lines': list(self.log)[first - self.log_start:]}
            if self.phase == 'failed': value['failure'] = self.failure
            if self.phase == 'done': value.update(closing=self.closing, closes_in=max(0, int(self.ended + AFTER_SUCCESS - now)))
            return value

    def finished(self):
        """Whether the page should close now; says why in the terminal."""
        with self.lock:
            idle = time.monotonic() - self.touched
            if self.phase == 'installing':
                if self.interrupted:
                    self.interrupted = False
                    say(f'\nThe installation continues in the background. Watch it at {self.origin}. You can close this terminal.')
                return False
            if self.phase == 'closed': return True
            if self.phase == 'done': return self.interrupted or time.monotonic() - self.ended > AFTER_SUCCESS
            if self.interrupted: say('\nStopped. The setup page is closed.' + (' Run the same command to continue the installation.' if self.marker() else ' Hakopod was not installed.'))
            elif idle > (FAILED_IDLE if self.phase == 'failed' else IDLE): say('\nThe setup page closed because nobody used it. Run the same command to open it again.')
            else: return False
            self.interrupted = True  # refuses an installation request that is still on its way
            return True

    def close(self):
        with self.lock:
            if self.phase != 'done': raise Problem('The installation has not finished.', status=HTTPStatus.CONFLICT)
            self.phase = 'closed'


class Server(ThreadingHTTPServer):
    daemon_threads, block_on_close, request_queue_size, timeout = True, False, 32, 0.5

    def __init__(self, port, setup, tls):
        self.address_family = socket.AF_INET6 if socket.has_dualstack_ipv6() else socket.AF_INET
        self.setup, self.tls, self.open, self.open_lock = setup, tls, {}, threading.Lock()
        names = {socket.gethostname(), socket.getfqdn()}
        self.names = {'localhost'} | {name.lower() for name in names} | {name.split('.')[0].lower() for name in names}
        self.files = {path: ((HERE / 'web-ui' / name).read_bytes(), kind) for path, (name, kind) in FILES.items()}
        super().__init__(('', port), Handler)

    def server_bind(self):
        if self.address_family == socket.AF_INET6: self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
        socket.socket.setsockopt(self.socket, socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.socket.bind(self.server_address)
        self.server_address = self.socket.getsockname()
        self.server_name, self.server_port = '', self.server_address[1]

    def process_request(self, request, address):
        key = client(address[0])
        with self.open_lock:
            if (len(self.open) >= MAX_CONNECTIONS - (0 if key == 'local' else LOCAL_PLACES)
                    or sum(entry[1] == key for entry in self.open.values()) >= MAX_PER_ADDRESS):
                return self.shutdown_request(request)
            self.open[id(request)] = [request, key, time.monotonic() + REQUEST_SECONDS]
        super().process_request(request, address)

    def finish_request(self, request, address):
        key, connection = id(request), request
        try:
            request.settimeout(REQUEST_SECONDS)
            encrypted = request.recv(1, socket.MSG_PEEK) == b'\x16'
            if encrypted:
                connection = self.tls.wrap_socket(request, server_side=True, do_handshake_on_connect=False)
                with self.open_lock: self.open[key][0] = connection
                connection.do_handshake()
            Handler(connection, address, self, encrypted, key)
        finally:
            with self.open_lock: self.open.pop(key, None)
            if connection is not request: self.shutdown_request(connection)

    def received(self, key):
        """The whole request arrived; its answer may take longer than the request limit."""
        with self.open_lock: self.open[key][2] = float('inf')

    def drop_slow(self):
        with self.open_lock: late = [entry[0] for entry in self.open.values() if entry[2] < time.monotonic()]
        for connection in late:
            try: socket.socket.shutdown(connection, socket.SHUT_RDWR)
            except OSError: pass

    def handle_error(self, request, address): pass  # failed handshakes and dropped clients

    def serve(self):
        while not self.setup.finished():
            self.handle_request()
            self.drop_slow()
        time.sleep(0.5)  # let the last answer leave
        self.server_close()


class Handler(BaseHTTPRequestHandler):
    def __init__(self, request, address, server, encrypted, key):
        self.encrypted, self.key = encrypted, key
        super().__init__(request, address, server)

    def log_message(self, *_): pass

    def answer(self, status, body=b'', kind='application/json', **headers):
        if not isinstance(body, bytes): body = json.dumps(body).encode()
        self.send_response_only(status)
        for name, value in {**HEADERS, 'Content-Type': kind, 'Content-Length': str(len(body)), 'Connection': 'close',
                            **{name.replace('_', '-'): value for name, value in headers.items()}}.items(): self.send_header(name, value)
        self.end_headers()
        self.wfile.write(body)

    def send_error(self, code, message=None, explain=None):
        self.answer(code, {'error': 'This request is not supported.'})

    def allowed_host(self):
        """IP addresses and this machine's names only, so another site's DNS name cannot reach the page."""
        values = self.headers.get_all('Host') or []
        match = re.fullmatch(r'(?:\[([0-9A-Fa-f:.]+)\]|([A-Za-z0-9.-]{1,253}))(?::([0-9]{1,5}))?', values[0]) if len(values) == 1 else None
        if not match: return ''
        name = (match[1] or match[2]).lower().rstrip('.')
        try: ipaddress.ip_address(name)
        except ValueError:
            if name not in self.server.names: return ''
        return values[0]

    def begin(self):
        """Common checks. Returns False when the request is already answered."""
        self.address = self.client_address[0].removeprefix('::ffff:')
        name = self.allowed_host()
        if not name:
            self.answer(HTTPStatus.MISDIRECTED_REQUEST, b"Open the setup page by the server's IP address.\n", 'text/plain; charset=utf-8')
        elif not self.encrypted:
            self.answer(HTTPStatus.TEMPORARY_REDIRECT, b'', 'text/plain; charset=utf-8', Location='https://' + name + '/')
        else: return True
        return False

    def session(self):
        try: cookie = SimpleCookie(self.headers.get('Cookie', '')).get(COOKIE)
        except CookieError: cookie = None
        return self.server.setup.signed_in(cookie.value if cookie else '')

    def do_GET(self):
        self.server.received(self.key)
        if not self.begin(): return
        url = urlsplit(self.path)
        if url.path in self.server.files: return self.answer(HTTPStatus.OK, *self.server.files[url.path])
        if not self.session(): return self.answer(HTTPStatus.UNAUTHORIZED, {'error': 'Enter the setup code.'})
        if url.path != '/api/state': return self.answer(HTTPStatus.NOT_FOUND, {'error': 'Not found.'})
        after = parse_qs(url.query).get('after', ['0'])[0]
        self.answer(HTTPStatus.OK, self.server.setup.state(int(after) if re.fullmatch(r'[0-9]{1,9}', after) else 0))

    def do_POST(self):
        if not self.begin(): return
        setup = self.server.setup
        # A browser always sends Origin with a POST; another site cannot forge it.
        if self.headers.get('Origin') != 'https://' + self.headers['Host'] or self.headers.get_content_type() != 'application/json':
            return self.answer(HTTPStatus.FORBIDDEN, {'error': 'This request did not come from the setup page.'})
        path = self.path
        length = self.headers.get('Content-Length', '')
        if not re.fullmatch(r'[0-9]{1,9}', length) or 'Transfer-Encoding' in self.headers: return self.answer(HTTPStatus.LENGTH_REQUIRED, {'error': 'The request has no length.'})
        if int(length) > MAX_BODY: return self.answer(HTTPStatus.REQUEST_ENTITY_TOO_LARGE, {'error': 'The request is too large.'})
        body = self.rfile.read(int(length))
        if path != '/api/unlock' and not self.session(): return self.answer(HTTPStatus.UNAUTHORIZED, {'error': 'Enter the setup code.'})
        try:
            body = json.loads(body, object_pairs_hook=host.no_duplicates)
            if not isinstance(body, dict): raise ValueError
        except (ValueError, RecursionError): return self.answer(HTTPStatus.BAD_REQUEST, {'error': 'The request is not valid JSON.'})
        self.server.received(self.key)
        try:
            if path == '/api/unlock':
                token = setup.unlock(body.get('code'), self.address, self.headers['Host'])
                return self.answer(HTTPStatus.OK, {}, Set_Cookie=f'{COOKIE}={token}; Path=/; Max-Age=43200; Secure; HttpOnly; SameSite=Strict')
            if path == '/api/review': setup.review(body)
            elif path == '/api/install': setup.start(body.get('review'))
            elif path == '/api/close':
                setup.close()
                return self.answer(HTTPStatus.OK, {})
            else: return self.answer(HTTPStatus.NOT_FOUND, {'error': 'Not found.'})
            self.answer(HTTPStatus.OK, setup.state())
        except Problem as problem:
            headers = {'Retry_After': str(problem.retry_after)} if problem.retry_after else {}
            self.answer(problem.status, {'error': setup.redact(str(problem)), 'field': problem.field}, **headers)
        except ValueError as error: self.answer(HTTPStatus.BAD_REQUEST, {'error': setup.redact(str(error))})
        except OSError: raise
        except Exception as error:
            # The message could contain input, so only its kind is shown.
            say('The setup page could not answer a request (' + type(error).__name__ + ').')
            self.answer(HTTPStatus.INTERNAL_SERVER_ERROR, {'error': 'The setup page had an internal error. Try again.'})


def certificate(directory, server_addresses):
    """A temporary certificate for this run. Returns the TLS context and its fingerprint."""
    key, cert = directory / 'web.key', directory / 'web.crt'
    names = ','.join(['DNS:localhost', 'IP:127.0.0.1', *('IP:' + address for address in server_addresses)])
    subprocess.run(['openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '2',
                    '-subj', '/CN=Hakopod setup', '-addext', 'subjectAltName=' + names, '-addext', 'extendedKeyUsage=serverAuth',
                    '-keyout', str(key), '-out', str(cert)], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=60)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.load_cert_chain(cert, key)
    key.unlink()
    digest = hashlib.sha256(ssl.PEM_cert_to_DER_cert(cert.read_text())).hexdigest().upper()
    return context, ':'.join(digest[index:index + 2] for index in range(0, 64, 2))


def check(port, version):
    """Refuse early what the setup page could not finish."""
    marker = Setup.marker()
    if marker and marker.get('completed'):
        raise ValueError('Hakopod is already installed on this server. To upgrade it, run: ' + UPGRADE)
    if marker:
        saved = host.config(ETC / 'config.json')
        if saved['version'] != version:
            raise ValueError(f'An unfinished installation of Hakopod {saved["version"]} exists. Run the installer again without --version to finish it.')
        if port in (saved['dashboard_port'], *saved['public_tcp_ports']):
            raise ValueError(f'The unfinished installation needs port {port} itself. Run the installer again with --web-port {port + 1}.')
    else:
        try: host.public_tcp_ports({'deployment_mode': 'self-hosted', 'dashboard_port': 0}, [port])
        except ValueError: raise ValueError(f'Port {port} cannot be used for the setup page. Choose another with --web-port, such as 3000.') from None
    if not host.port_free(port): raise ValueError(busy(port))


def busy(port):
    return (f'Port {port} is already in use, so the setup page cannot open.\n'
            f'- It may be an earlier setup page. Continue there, or stop it with: {STOP}\n'
            '  This never stops an installation that is running.\n'
            f'- If another program uses the port, add --web-port with a free port, such as {port + 1}, '
            'or answer the questions in this terminal with --terminal.')


def instructions(server_addresses, port, code, fingerprint):
    first = server_addresses[0] if public(server_addresses[0]) else '<server-public-ip>'
    lines = ['', 'Hakopod setup is ready. Open this link in your browser:', '',
             *(f'  https://{address}:{port}/#code={code}' for address in server_addresses), '',
             'Setup code, if the page asks for it: ' + code, '',
             'Your browser will warn that the connection is not private. That is expected, because this server',
             'just made its own certificate. The certificate is genuine if its SHA-256 fingerprint is:',
             '  ' + fingerprint, '',
             'If the page does not open:',
             f'- On a cloud server, use its public IP address, and allow TCP port {port} from your address in',
             '  its firewall or security group.',
             f'- Or connect through SSH from your computer: ssh -L {port}:127.0.0.1:{port} <your-ssh-user>@{first}',
             f'  Then open https://localhost:{port}/#code={code}',
             '- Or press Ctrl+C and answer the questions in the terminal instead:', '  ' + TERMINAL, '',
             f'Port {port} must be reachable only during setup. Press Ctrl+C to stop.']
    say('\n'.join(lines))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--artifact-dir', required=True, type=Path)
    parser.add_argument('--arch', required=True, choices=('amd64', 'arm64'))
    parser.add_argument('--version', required=True)
    parser.add_argument('--web-port', type=int, default=3000)
    parser.add_argument('--check', action='store_true', help='Only report whether the setup page can open')
    parser.add_argument('--own-artifacts', action='store_true', help='Remove the artifact directory when the page ends')
    args = parser.parse_args(argv)
    for number in STOPS: signal.signal(number, signal.default_int_handler)
    signal.signal(signal.SIGQUIT, signal.SIG_IGN)  # it would end the terminal's process and leave the page open
    os.umask(0o077)
    # Exactly one process removes these directories: this one, and after the fork the page itself.
    owned, child = [args.artifact_dir] if args.own_artifacts else [], None
    try:
        signal.pthread_sigmask(signal.SIG_UNBLOCK, STOPS)  # the bootstrap blocked them for the hand-over
        if os.geteuid() != 0: raise ValueError('Run the installer as root')
        check(args.web_port, args.version)
        if shutil.which('ip') and not addresses(): raise ValueError(NO_ADDRESS)
        if args.check: return 0
        if not shutil.which('openssl') or not shutil.which('ip'):
            say('Adding missing system packages: ' + ', '.join(prerequisites.missing({})))
            prerequisites.install({})
        server_addresses = addresses()
        if not server_addresses: raise ValueError(NO_ADDRESS)
        work = Path(tempfile.mkdtemp(prefix='hakopod-web-')); owned.append(work)
        tls, fingerprint = certificate(work, server_addresses)
        setup = Setup(args.artifact_dir.resolve(), args.arch, args.version, args.web_port, work, server_addresses)
        try: server = Server(args.web_port, setup, tls)
        except OSError: raise ValueError(busy(args.web_port)) from None
        alive, held = os.pipe()  # the page and its installation hold one end, so the other shows when both have ended
        instructions(server_addresses, args.web_port, setup.code, fingerprint)
        signal.pthread_sigmask(signal.SIG_BLOCK, STOPS)  # no signal may arrive before each side has its handlers
        child = os.fork()
        signal.signal(signal.SIGHUP, signal.SIG_IGN)
        if not child:
            # Away from the terminal's session, so that closing SSH does not end the installation.
            os.setsid()
            os.close(alive); setup.held = (held,)
            for number in (signal.SIGINT, signal.SIGTERM): signal.signal(number, lambda *_: setattr(setup, 'interrupted', True))
            signal.pthread_sigmask(signal.SIG_UNBLOCK, STOPS)
            try: server.serve()
            finally:
                if setup.thread: setup.thread.join()  # the installation still needs its files
            return 0 if setup.phase in ('done', 'closed') else 1
        os.close(held); server.server_close()
        def forward(number, _):
            with contextlib.suppress(ProcessLookupError): os.kill(child, number)
        for number in (signal.SIGINT, signal.SIGTERM): signal.signal(number, forward)
        signal.pthread_sigmask(signal.SIG_UNBLOCK, STOPS)
        code = os.waitstatus_to_exitcode(os.waitpid(child, 0)[1])
        if code >= 0: return code
        child = None  # it was killed and removed nothing
        for number in (signal.SIGINT, signal.SIGTERM): signal.signal(number, signal.SIG_IGN)
        abandoned(alive, work)
        return 128 - code
    finally:
        if not child:
            for path in owned: shutil.rmtree(path, ignore_errors=True)


def abandoned(alive, work):
    """The page was killed. Wait for an installation that is still running, and say how it ended."""
    say('\nThe setup page stopped unexpectedly.')
    if not select.select([alive], [], [], 0)[0]:
        say('The installation continues without it. You can close this terminal.')
        os.read(alive, 1)
    marker = Setup.marker()
    if marker and marker.get('completed'):
        # The page removes this file after a success, once it has read the next steps from it.
        try: steps = (work / 'install.log').read_text(errors='replace').partition('@step finish\n')[2]
        except FileNotFoundError: steps = 'The next steps are shown above.'
        say('\nHakopod is running.\n' + steps)
    else: say('Run the same command again to continue.')


if __name__ == '__main__':
    try: sys.exit(main())
    except KeyboardInterrupt:
        say('\nStopped. Hakopod was not installed.'); sys.exit(130)
    except (ValueError, OSError, subprocess.SubprocessError) as error:
        print('Hakopod installer: ' + str(error), file=sys.stderr); sys.exit(1)
