"""The setup page: access, secrets, configuration and the installation it starts. No host changes."""
import contextlib
import http.client
import importlib.util
import json
import os
from pathlib import Path
import pty
import re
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
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('installer_web', HERE / 'web.py')
web = importlib.util.module_from_spec(spec); spec.loader.exec_module(web)

VERSION = '0.1.0-dev'
DATABASE_URL = 'postgresql://owner:p%40ss-w0rd-value@db.example.test/hakopod?sslmode=verify-full'
# Stands in for scripts/install.sh. It leaves the ownership marker as the real one does,
# prints secrets as a careless tool would, and fails while the file `fail` exists.
INSTALL = '''#!/usr/bin/env bash
printf '%s\\n' "$*" >> "$ROOT/arguments"; echo $$ $PPID > "$ROOT/pids"
echo '@step check'; echo 'Hakopod plan'
while [ -e "$ROOT/hold" ]; do sleep 0.05; done
[ ! -e "$ROOT/fail-early" ] || { echo 'Installer: Port 443 is already in use' >&2; exit 1; }
mkdir -p "$ROOT/etc/secrets"
if [ ! -e "$ROOT/etc/installation.json" ]; then
  echo '{"schema_version": 1, "completed": false}' > "$ROOT/etc/installation.json"
  while [ $# -gt 0 ]; do [ "$1" != --config ] || cp "$2" "$ROOT/etc/config.json"; shift; done
  echo generated-setup-token > "$ROOT/etc/secrets/setup-token"
fi
echo '@step kubernetes'
cat "$ROOT/etc/secrets/setup-token" "$ROOT"/work/*secret "$ROOT/work/database-url" 2>/dev/null
echo 'connect postgresql://someone:else@host/db'
[ ! -e "$ROOT/fail" ] || { echo 'Installer: K3s is not ready. Fix the cause, then resume' >&2; exit 1; }
echo '{"schema_version": 1, "completed": true}' > "$ROOT/etc/installation.json"
echo '@step finish'
echo 'Open the dashboard: https://console.example.test:8443'
echo 'Show the setup token on this server: sudo cat /etc/hakopod/secrets/setup-token'
'''
ANSWERS = dict(app_domain='apps.example.test', node_ip='192.0.2.10', dashboard_mode='https', dashboard_host='console.example.test',
               dashboard_port=8443, dashboard_certificate='letsencrypt', acme_email='owner@example.test')


class Browser:
    """Requests as the page sends them."""
    port, cookie = 0, ''

    def request(self, method, path, body=None, **headers):
        connection = http.client.HTTPSConnection('127.0.0.1', self.port, timeout=20, context=ssl._create_unverified_context())
        values = {'Host': f'127.0.0.1:{self.port}', 'Cookie': self.cookie}
        if method == 'POST': values.update({'Origin': f'https://127.0.0.1:{self.port}', 'Content-Type': 'application/json'})
        values.update({name.replace('_', '-'): value for name, value in headers.items()})
        if body is not None and not isinstance(body, bytes): body = json.dumps(body).encode()
        connection.request(method, path, body, {name: value for name, value in values.items() if value is not None})
        response = connection.getresponse(); data = response.read(); connection.close()
        return response, json.loads(data) if response.headers.get_content_type() == 'application/json' else data

    def enter(self, code):
        response, _ = self.request('POST', '/api/unlock', {'code': code})
        self.assertEqual(response.status, 200)
        self.cookie = response.headers['Set-Cookie'].split(';')[0]
        return response


class WebTests(Browser, unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(); self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        for name in ('etc', 'work', 'scripts', 'artifacts'): (self.root / name).mkdir()
        (self.root / 'scripts/install.sh').write_text(INSTALL)
        self.preflight = []  # lines that preflight prints before it fails
        self.said = []
        self.answers = dict(ANSWERS)
        real_tool = web.tool
        def tool(*arguments, **options):
            if arguments[1] in ('preflight', 'platform-preflight'): return (1, self.preflight) if self.preflight else (0, [])
            if arguments[:2] == ('host.py', 'plan'): return 0, ['Dashboard plan']
            return real_tool(*arguments, **options)
        for target, value in (('ETC', self.root / 'etc'), ('tool', tool), ('say', self.said.append)):
            change = patch.object(web, target, value); change.start(); self.addCleanup(change.stop)
        environment = patch.dict(os.environ, {'ROOT': str(self.root)}); environment.start(); self.addCleanup(environment.stop)
        self.addCleanup(lambda: [(self.root / name).unlink(missing_ok=True) for name in ('hold',)])

    def setup(self, port=3000):
        value = web.Setup(self.root / 'artifacts', 'amd64', VERSION, port, self.root / 'work', ['192.0.2.10'])
        real_run = value.run
        value.run = lambda command: real_run(['bash', str(self.root / 'scripts/install.sh'), *command[2:]])
        return value

    @contextlib.contextmanager
    def serving(self):
        tls, self.fingerprint = web.certificate(self.root / 'work', ['127.0.0.1'])
        setup = self.setup()
        server = self.server = web.Server(0, setup, tls)
        self.port, self.cookie = server.server_port, ''
        thread = threading.Thread(target=server.serve); thread.start()
        try: yield setup
        finally:
            (self.root / 'hold').unlink(missing_ok=True)
            self.wait(setup, lambda: setup.phase != 'installing')
            setup.interrupted = True; thread.join(10)
            self.assertFalse(thread.is_alive())

    def wait(self, setup, condition):
        deadline = time.monotonic() + 20
        while not condition():
            self.assertLess(time.monotonic(), deadline, setup.phase); time.sleep(0.02)

    def unlock(self, setup): return self.enter(setup.code)

    # Access

    def test_without_a_session_only_static_files_are_served(self):
        with self.serving() as setup:
            for path in web.FILES:
                response, body = self.request('GET', path)
                self.assertEqual(response.status, 200)
                self.assertNotIn(VERSION.encode(), body)
                self.assertNotIn(b'192.0.2.10', body)
                for name, value in web.HEADERS.items(): self.assertEqual(response.headers[name], value)
                self.assertIsNone(response.headers['Server'])
            for method, path in (('GET', '/api/state'), ('GET', '/anything'), ('POST', '/api/review'), ('POST', '/api/install'), ('POST', '/api/close')):
                response, body = self.request(method, path, {} if method == 'POST' else None)
                self.assertEqual((response.status, body), (401, {'error': 'Enter the setup code.'}), path)
            self.assertEqual(self.request('GET', '/api/state', Cookie=web.COOKIE + '=wrong')[0].status, 401)
            self.assertEqual(setup.phase, 'form')

    def test_code_is_random_single_use_and_becomes_a_strict_cookie(self):
        with self.serving() as setup:
            code = setup.code
            self.assertRegex(code, r'^[0-9a-f]{32}$')
            self.assertNotEqual(code, self.setup().code)
            cookie = self.unlock(setup).headers['Set-Cookie']
            for attribute in ('Secure', 'HttpOnly', 'SameSite=Strict', 'Path=/'): self.assertIn(attribute, cookie)
            self.assertNotIn('Domain', cookie)
            self.assertEqual(self.request('GET', '/api/state')[0].status, 200)
            self.assertEqual(self.request('POST', '/api/unlock', {'code': code})[0].status, 403)
            self.assertIn(f'https://127.0.0.1:{self.port}/#code={setup.code}', '\n'.join(self.said))  # the replacement goes to the terminal only
            first = self.cookie
            self.unlock(setup)
            self.assertEqual(self.request('GET', '/api/state', Cookie=first)[0].status, 401)

    def test_wrong_codes_lock_the_address(self):
        setup = self.setup()
        for _ in range(web.WRONG_CODES):
            with self.assertRaisesRegex(web.Problem, 'not correct'): setup.unlock('0' * 32, '198.51.100.7')
        with self.assertRaises(web.Problem) as locked: setup.unlock(setup.code, '198.51.100.7')
        self.assertEqual(locked.exception.status, 429)
        self.assertGreater(locked.exception.retry_after, 0)
        self.assertTrue(setup.unlock(setup.code.upper(), '198.51.100.8'))
        with patch.object(web.time, 'monotonic', return_value=time.monotonic() + web.LOCK_SECONDS + 1):
            self.assertTrue(setup.unlock(setup.code, '198.51.100.7'))
        for index in range(1100):
            with self.assertRaises(web.Problem): setup.unlock(None, f'10.0.{index // 256}.{index % 256}')
        self.assertLessEqual(len(setup.failures), 1000)
        for index in range(web.WRONG_CODES):  # one IPv6 network counts as one client
            with self.assertRaises(web.Problem): setup.unlock('', '2001:db8::' + str(index))
        with self.assertRaises(web.Problem) as locked: setup.unlock(setup.code, '2001:db8::ffff')
        self.assertEqual(locked.exception.status, 429)

    def test_foreign_origins_and_host_names_are_refused(self):
        with self.serving() as setup:
            self.unlock(setup)
            for headers in ({'Origin': None}, {'Origin': 'https://evil.example'}, {'Origin': f'http://127.0.0.1:{self.port}'},
                            {'Origin': 'null'}, {'Content_Type': 'text/plain'}):
                self.assertEqual(self.request('POST', '/api/review', self.answers, **headers)[0].status, 403, headers)
            self.assertEqual(setup.phase, 'form')
            for name in ('evil.example', 'evil.example:3000', '127.0.0.1.evil.example', 'user@127.0.0.1', '127.0.0.1/x', ''):
                self.assertEqual(self.request('GET', '/', Host=name)[0].status, 421, name)
            for name in ('localhost:3000', '203.0.113.9:3000', '[2001:db8::1]:3000', socket.gethostname()):
                self.assertEqual(self.request('GET', '/', Host=name)[0].status, 200, name)

    def test_plain_http_is_sent_to_https(self):
        with self.serving():
            connection = http.client.HTTPConnection('127.0.0.1', self.port, timeout=10)
            connection.request('GET', '/api/state'); response = connection.getresponse(); response.read()
            self.assertEqual((response.status, response.headers['Location']), (307, f'https://127.0.0.1:{self.port}/'))
            connection.close()
            connection.request('GET', '/', headers={'Host': 'evil.example'}); response = connection.getresponse(); response.read()
            self.assertEqual((response.status, response.headers['Location']), (421, None))
            connection.close()

    def test_requests_and_connections_are_bounded(self):
        with self.serving() as setup, patch.object(web, 'REQUEST_SECONDS', 1):
            self.unlock(setup)
            self.assertEqual(self.request('POST', '/api/review', None, Content_Length='70000')[0].status, 413)
            self.assertEqual(self.request('POST', '/api/review', b'{"a":1,"a":2}')[0].status, 400)
            self.assertEqual(self.request('POST', '/api/review', b'[]')[0].status, 400)
            self.assertEqual(self.request('PUT', '/')[0].status, 501)
            idle = [socket.create_connection(('127.0.0.1', self.port), timeout=10) for _ in range(web.MAX_PER_ADDRESS)]
            extra = socket.create_connection(('127.0.0.1', self.port), timeout=10)
            with contextlib.suppress(ConnectionError): self.assertEqual(extra.recv(1), b'')
            for connection in idle: self.assertEqual(connection.recv(1), b'')  # dropped after the time limit
            for connection in (*idle, extra): connection.close()
            self.assertEqual(self.request('GET', '/')[0].status, 200)

    def test_a_slowly_sent_request_is_dropped(self):
        with self.serving(), patch.object(web, 'REQUEST_SECONDS', 1):
            with ssl._create_unverified_context().wrap_socket(socket.create_connection(('127.0.0.1', self.port), timeout=10)) as slow:
                began = time.monotonic()
                with self.assertRaises(OSError):  # each byte arrives in time, the whole request does not
                    while time.monotonic() - began < 6: slow.sendall(b'G'); time.sleep(0.1)

    def test_one_network_cannot_take_all_connections(self):
        self.assertEqual(len({web.client('2001:db8::' + str(index)) for index in range(5)}), 1)
        self.assertNotEqual(web.client('2001:db8::1'), web.client('2001:db8:0:1::1'))
        self.assertEqual({web.client(address) for address in ('::1', '127.0.0.1', '::ffff:127.0.0.1')}, {'local'})
        self.assertEqual(web.client('::ffff:192.0.2.1'), '192.0.2.1')
        with self.serving(), patch.object(web.ThreadingHTTPServer, 'process_request'):
            refused = []
            self.server.shutdown_request = lambda request: (refused.append(request), request.close())
            def connect(address):
                before, request = len(refused), socket.socket()
                self.addCleanup(request.close); self.server.process_request(request, (address, 1))
                return len(refused) == before
            self.assertEqual([connect('2001:db8::' + str(index)) for index in range(web.MAX_PER_ADDRESS + 1)], [True] * web.MAX_PER_ADDRESS + [False])
            others = [connect('192.0.2.' + str(index)) for index in range(web.MAX_CONNECTIONS)]
            self.assertEqual(others.count(True), web.MAX_CONNECTIONS - web.MAX_PER_ADDRESS - web.LOCAL_PLACES)
            self.assertTrue(all(connect('127.0.0.1') for _ in range(web.LOCAL_PLACES)))
            self.assertFalse(connect('127.0.0.1'))
            self.server.open.clear()

    def test_certificate_matches_the_printed_fingerprint(self):
        with self.serving():
            with socket.create_connection(('127.0.0.1', self.port), timeout=10) as plain, \
                    ssl._create_unverified_context().wrap_socket(plain) as connection:
                actual = web.hashlib.sha256(connection.getpeercert(True)).hexdigest().upper()
            self.assertEqual(self.fingerprint.replace(':', ''), actual)
            self.assertFalse((self.root / 'work/web.key').exists())

    # Configuration

    def test_configuration_uses_the_installers_own_validation(self):
        setup = self.setup()
        config = setup.configuration(self.answers)
        self.assertEqual(config['dashboard_origin'], 'https://console.example.test:8443')
        self.assertEqual((config['version'], config['deployment_mode'], config['supervisor_host']), (VERSION, 'self-hosted', '192.0.2.10'))
        ssh = setup.configuration(dict(app_domain='apps.example.test', node_ip='192.0.2.10', dashboard_mode='ssh', acme='off'))
        self.assertEqual((ssh['dashboard_port'], ssh['dashboard_origin']), (3001, 'http://localhost:3001'))
        mixed = setup.configuration(dict(self.answers, app_domain='Apps.Example.Test', dashboard_host='Console.Example.Test'))
        self.assertEqual((mixed['app_domain'], mixed['dashboard_origin']), ('apps.example.test', 'https://console.example.test:8443'))
        for changes, field in (({'node_name': 'Not valid'}, 'node_name'), ({'app_domain': 'https://x'}, 'app_domain'), ({'node_ip': '127.0.0.1'}, 'node_ip'),
                               ({'dashboard_host': 'console.apps.example.test'}, 'dashboard_host'), ({'dashboard_host': 'a/b'}, 'dashboard_host'),
                               ({'dashboard_host': ''}, 'dashboard_host'), ({'acme_email': 'nobody'}, 'acme_email'),
                               ({'max_pods': 5}, 'max_pods'), ({'max_pods': 'many'}, 'max_pods'), ({'dashboard_port': 6443}, 'dashboard_port'),
                               ({'public_tcp_ports': [80]}, 'public_tcp_ports'), ({'dashboard_certificate': 'provided'}, 'tls_cert_file'),
                               ({'database_mode': 'external'}, 'database_url'), ({'unknown': 1}, ''), ({'version': '9.9.9'}, ''),
                               ({'database_url_file': '/etc/shadow'}, ''), ({'oauth': {'github': {'client_id': 'x'}}}, 'github_secret'),
                               ({'database_mode': 'external', 'database_url': 'postgresql://a:b@localhost/x'}, 'database_url')):
            with self.subTest(changes=changes), self.assertRaises(web.Problem) as refused:
                setup.configuration(dict(self.answers, **changes))
            self.assertEqual(refused.exception.field, field)

    def test_setup_page_port_is_never_reused(self):
        setup = self.setup()
        self.assertEqual(setup.state()['ports'], {'ssh': 3001, 'https': 8443})
        for changes in ({'dashboard_mode': 'ssh', 'dashboard_certificate': 'provided', 'dashboard_port': 3000}, {'public_tcp_ports': [3000]}):
            with self.assertRaisesRegex(web.Problem, 'setup page uses port 3000.*such as 3001'):
                setup.configuration(dict(self.answers, **changes))
        self.assertEqual(self.setup(port=3900).state()['ports']['ssh'], 3000)

    def test_refuses_to_start_where_it_could_not_finish(self):
        with patch.object(web.host, 'port_free', return_value=True):
            web.check(3000, VERSION)
            for port in (22, 443, 6443, 8443, 0, 70000):
                with self.assertRaisesRegex(ValueError, '--web-port'): web.check(port, VERSION)
            marker = self.root / 'etc/installation.json'
            marker.write_text('{"completed": true}')
            with self.assertRaisesRegex(ValueError, 'already installed.*--upgrade'): web.check(3000, VERSION)
            marker.write_text('{"completed": false}')
            saved = dict(web.host.DEFAULTS, app_domain='apps.example.test', node_ip='192.0.2.10', acme='off')
            (self.root / 'etc/config.json').write_text(json.dumps(saved))
            with self.assertRaisesRegex(ValueError, 'without --version'): web.check(3000, '9.9.9')
            with self.assertRaisesRegex(ValueError, 'needs port 3000 itself.*--web-port 3001'): web.check(3000, VERSION)
            web.check(3001, VERSION)
            marker.unlink()
        with patch.object(web.host, 'port_free', return_value=False), self.assertRaisesRegex(ValueError, r'(?s)Port 3000 is already in use.*earlier setup page.*pkill.*never stops an installation.*--web-port.*--terminal'):
            web.check(3000, VERSION)

    def test_only_a_listening_program_makes_a_port_busy(self):
        with socket.create_server(('0.0.0.0', 0)) as listener:
            port = listener.getsockname()[1]
            client = socket.create_connection(('127.0.0.1', port))
            connection, _ = listener.accept()
            self.assertFalse(web.host.port_free(port))
            connection.close(); client.close()
        if sys.platform == 'linux': self.assertTrue(web.host.port_free(port))

    def test_advice_after_a_timeout_depends_on_the_step(self):
        message = 'timed out waiting for the condition'
        self.assertIn('did not start in time', web.advice(message, 'database'))
        self.assertIn('DNS records', web.advice(message, 'certificates'))

    # Installation

    def test_browser_flow_survives_reloads_and_hides_secrets(self):
        (self.root / 'hold').touch()
        answers = dict(self.answers, database_mode='external', database_url=DATABASE_URL,
                       oauth={'github': {'client_id': 'client', 'client_secret': 'github-secret-value'}})
        with self.serving() as setup:
            self.unlock(setup)
            self.assertEqual(self.request('POST', '/api/install', {})[0].status, 409)
            response, state = self.request('POST', '/api/review', answers)
            self.assertEqual((response.status, state['phase'], state['review']['problems']), (200, 'review', []), state)
            self.assertEqual(state['saved'], ['database-url', 'github-secret'])
            for name in state['saved']: self.assertEqual((self.root / 'work' / name).stat().st_mode & 0o777, 0o600)
            self.assertEqual([record['name'] for record in state['review']['dns']], ['*.apps.example.test', 'console.example.test'])
            self.assertIn('8443', [port['port'] for port in state['review']['ports']])
            # Reviewing again without retyping keeps the saved secrets; only the shown plan can be installed.
            del answers['database_url']; answers['oauth']['github']['client_secret'] = ''
            _, second = self.request('POST', '/api/review', answers)
            self.assertEqual(second['phase'], 'review')
            self.assertEqual(self.request('POST', '/api/install', {'review': state['review']['id']})[0].status, 409)
            response, started = self.request('POST', '/api/install', {'review': second['review']['id']})
            self.assertEqual((response.status, started['phase']), (200, 'installing'))
            for path in ('/api/install', '/api/review'): self.assertEqual(self.request('POST', path, answers)[0].status, 409)
            setup.interrupted = True  # Ctrl+C during the installation
            self.wait(setup, lambda: not setup.interrupted)
            self.assertIn('continues in the background', self.said[-1])
            self.assertEqual(self.request('GET', '/api/state')[1]['phase'], 'installing')
            (self.root / 'hold').unlink()
            self.wait(setup, lambda: setup.phase == 'done')
            _, final = self.request('GET', '/api/state')
            self.assertTrue(all(step['state'] == 'done' for step in final['steps']))
            self.assertNotIn('Start the database', [step['label'] for step in final['steps']])
            self.assertEqual(final['closing'][1], 'Show the setup token on this server: sudo cat /etc/hakopod/secrets/setup-token')
            self.assertEqual(self.request('GET', f'/api/state?after={final["log"]["next"]}')[1]['log']['lines'], [])
            everything = json.dumps([state, second, started, final]) + '\n'.join(self.said) + (self.root / 'arguments').read_text()
            for secret in (DATABASE_URL, 'p%40ss-w0rd-value', 'p@ss-w0rd-value', 'github-secret-value', 'generated-setup-token', 'someone:else'):
                self.assertNotIn(secret, everything)
            self.assertIn('[hidden]', '\n'.join(final['log']['lines']))
            for name in ('database-url', 'install.log'): self.assertFalse((self.root / 'work' / name).exists())
            self.assertEqual(self.request('POST', '/api/close', {})[0].status, 200)
            self.wait(setup, setup.finished)

    def test_a_password_that_is_an_ordinary_word_does_not_damage_the_text(self):
        setup = self.setup()
        def shown(password, text):
            setup.values = {f'postgresql://owner:{password}@db.example.test/hakopod'}
            return setup.redact(text)
        command = 'sudo cat /etc/hakopod/secrets/setup-token'
        for word in ('hakopod', 'secrets', 'a', 'example'):
            setup.answers = {'app_domain': 'apps.example.test'}
            self.assertEqual(shown(word, command), command)
            for text in (f'postgresql://owner:{word}@db.example.test/hakopod', f'url=//owner:{word}@db', f'password={word}', f'PASSWORD: {word}'):
                self.assertNotRegex(shown(word, text), rf'[:=]\s*{word}(@|$)')
        for password in ('Tr0ub4dor', 'x9', 'p%40ss-w0rd', 'correcthorse'):
            for form in (password, web.database.unquote(password)):
                self.assertEqual(shown(password, f'login "{form}" failed'), 'login "[hidden]" failed')
        for form in ("password='blue horse 77'", 'password="blue horse 77"', 'password=blue horse 77', '{"password": "blue horse 77"}'):
            self.assertNotRegex(shown('blue%20horse%2077', form), 'blue|horse|77')
        self.assertEqual(shown('hakopod', '{"password": "hakopod", "user": "owner"}'), '{"password": [hidden], "user": "owner"}')
        # After a restart only the installed secrets are known.
        (self.root / 'etc/secrets').mkdir(); (self.root / 'etc/secrets/database-url').write_text(DATABASE_URL + '\n')
        setup.values = set()
        self.assertNotIn('p@ss-w0rd-value', setup.redact('login p@ss-w0rd-value ' + DATABASE_URL))

    def test_problems_block_the_installation_and_say_what_to_do(self):
        setup = self.setup()
        self.preflight = ['Installer: Port 443 is already in use']
        setup.review(self.answers)
        self.assertEqual(setup.review_result['problems'][0]['message'], 'Port 443 is already in use')
        self.assertIn('ss -ltnp', setup.review_result['problems'][0]['fix'])
        with self.assertRaisesRegex(web.Problem, 'Solve the problems'): setup.start(setup.review_result['id'])
        self.preflight = ['Installer: Prerequisite package did not provide: flock']
        with patch.object(web.prerequisites, 'missing', return_value=['util-linux']): setup.review(self.answers)
        self.assertEqual((setup.review_result['problems'], len(setup.review_result['notes'])), ([], 1))

    def install(self, setup):
        setup.start((setup.review_result or {}).get('id'))
        self.wait(setup, lambda: setup.phase != 'installing')

    def test_retry_starts_again_before_and_resumes_after_ownership(self):
        setup = self.setup(); setup.review(self.answers)
        (self.root / 'fail-early').touch(); self.install(setup)
        self.assertEqual((setup.phase, setup.failure['can_edit']), ('failed', True))
        self.assertEqual(setup.state()['steps'][0]['state'], 'failed')
        (self.root / 'fail-early').unlink(); (self.root / 'fail').touch(); self.install(setup)
        self.assertEqual((setup.failure['message'], setup.failure['can_edit']), ('K3s is not ready. Fix the cause, then resume', False))
        with self.assertRaisesRegex(web.Problem, 'cannot change'): setup.review(self.answers)
        (self.root / 'fail').unlink(); self.install(setup)
        self.assertEqual(setup.phase, 'done')
        calls = (self.root / 'arguments').read_text().splitlines()
        self.assertEqual(['--resume' in call for call in calls], [False, False, True])
        self.assertTrue(all('--yes' in call and '--version ' + VERSION in call for call in calls))
        self.assertIn('--config ' + str(self.root / 'etc/config.json'), calls[2])

    def test_a_later_run_offers_to_resume_an_unfinished_installation(self):
        first = self.setup(); first.review(self.answers)
        (self.root / 'fail').touch(); self.install(first); (self.root / 'fail').unlink()
        later = self.setup()
        state = later.state()
        self.assertEqual((state['phase'], state['resume']['domain']), ('resume', 'apps.example.test'))
        self.install(later)
        self.assertEqual(later.phase, 'done')
        self.assertIn('--resume', (self.root / 'arguments').read_text().splitlines()[-1])

    def test_page_closes_when_idle_after_success_or_on_interrupt(self):
        setup = self.setup()
        self.assertFalse(setup.finished())
        now = time.monotonic()
        with patch.object(web.time, 'monotonic', return_value=now + web.IDLE + 5): self.assertTrue(setup.finished())
        with self.assertRaises(web.Problem): setup.start()
        setup = self.setup(); setup.interrupted = True
        self.assertTrue(setup.finished())
        self.assertIn('Hakopod was not installed', self.said[-1])
        self.assertFalse((self.root / 'arguments').exists())
        setup = self.setup(); setup.review(self.answers); self.install(setup)
        self.assertFalse(setup.finished())
        with patch.object(web.time, 'monotonic', return_value=setup.ended + web.AFTER_SUCCESS + 5): self.assertTrue(setup.finished())

    def test_log_is_bounded_and_readable(self):
        setup = self.setup()
        for index in range(web.LOG_LINES + 50): setup.record(f'\x1b[32mline {index}\x1b[0m\n')
        setup.record('10%\r100% ' + 'x' * 5000 + '\n')
        setup.phase = 'installing'
        log = setup.state()['log']
        self.assertEqual((len(log['lines']), log['first'], log['lines'][0]), (web.LOG_LINES, 51, 'line 51'))
        self.assertTrue(log['lines'][-1].startswith('100%') and len(log['lines'][-1]) == 1000)

    # The kit

    def test_terminal_text_names_every_way_in(self):
        web.instructions(['10.0.0.4'], 3000, 'c' * 32, 'AA:BB')
        text = self.said[-1]
        for part in ('https://10.0.0.4:3000/#code=' + 'c' * 32, 'AA:BB', 'firewall', 'ssh -L 3000:127.0.0.1:3000 <your-ssh-user>@<server-public-ip>', '--terminal', 'only during setup'):
            self.assertIn(part, text)
        web.instructions(['1.1.1.1'], 3000, 'c' * 32, 'AA:BB')
        self.assertIn('<your-ssh-user>@1.1.1.1', self.said[-1])

    def test_host_installer_explains_the_next_steps(self):
        script = (HERE.parent / 'scripts/install.sh').read_text()
        function = re.search(r'^step\(\) .*$', script, re.M)[0]
        ending = script[script.index("printf '\\nHakopod is running"):]
        def lines(steps, mode='ssh', address='10.0.0.4'):
            values = dict(cfg_dashboard_mode=mode, cfg_dashboard_port='3001', cfg_dashboard_origin='http://localhost:3001', cfg_supervisor_host=address, HAKOPOD_INSTALL_STEPS=steps)
            return subprocess.run(['bash', '-euc', function + '\n' + ending], env=dict(os.environ, **values), check=True, capture_output=True, text=True).stdout.splitlines()
        page = lines('yes')
        self.assertEqual(page[:3], ['', 'Hakopod is running.', '@step finish'])
        self.assertEqual(page[3:], ['Open an SSH tunnel from your computer: ssh -L 3001:127.0.0.1:3001 <your-ssh-user>@<server-public-ip>',
                                    'Open the dashboard: http://localhost:3001',
                                    'Show the setup token on this server: sudo cat /etc/hakopod/secrets/setup-token',
                                    'Enter this token in the dashboard, then create your owner account with your own name, email and password.'])
        terminal = lines('')
        self.assertEqual(terminal[:-1], page[:2] + page[3:])
        self.assertIn('installer/README.md', terminal[-1])
        self.assertNotIn('tunnel', '\n'.join(lines('', 'https')))
        for address in ('1.1.1.1', 'cluster.example.test'): self.assertIn('<your-ssh-user>@' + address, lines('yes', address=address)[3])

    def test_steps_match_the_host_installer_and_stay_silent_in_a_terminal(self):
        script = (HERE.parent / 'scripts/install.sh').read_text()
        self.assertEqual(re.findall(r'^ *step ([a-z]+)$', script, re.M), [name for name, _ in web.STEPS] + ['finish'])
        function = re.search(r'^step\(\) .*$', script, re.M)[0]
        for value, expected in (('', ''), ('yes', '@step check\n')):
            result = subprocess.run(['bash', '-c', function + '\nstep check'], env=dict(os.environ, HAKOPOD_INSTALL_STEPS=value), capture_output=True, text=True)
            self.assertEqual((result.returncode, result.stdout), (0, expected))

    def test_page_is_self_contained_and_matches_the_server(self):
        files = {name: (HERE / 'web-ui' / name).read_text() for name, _ in web.FILES.values()}
        self.assertEqual({path.name for path in (HERE / 'web-ui').iterdir()}, set(files))
        self.assertLess(sum(map(len, files.values())), 128 * 1024)
        page = files['index.html']
        self.assertNotRegex(page, r'(?i)(?:src|href)="(?:https?:)?//|\sstyle=|\son[a-z]+=|<style|<script(?! src=)')
        self.assertNotRegex(files['app.css'], r'url\(|@import')
        self.assertNotIn('innerHTML', files['app.js'])
        # The code leaves the address bar and the history before anything else happens.
        arrival = re.search(r'function arrive\(\) \{.*?\n\}', files['app.js'], re.S)[0]
        self.assertRegex(arrival, r"(?s)location\.hash.*history\.replaceState\(null, '', location\.pathname\);.*poll\(code\)")
        self.assertIn(f'after {web.IDLE // 60} minutes without use', page)
        names = set(re.findall(r'name="([a-z0-9_]+)"', page)) - {'viewport', 'color', 'robots', 'code', 'dashboard_host', 'database_url'}
        self.assertLessEqual(names, set(web.host.DEFAULTS))
        self.assertEqual(set(web.host.DEFAULTS) - names, {'schema_version', 'version', 'deployment_mode', 'dashboard_origin', 'database_url_file', 'oauth', 'node_ip'})


# Runs the real web.py, with a stand-in for the host: no root, no preflight, an own /etc/hakopod.
DRIVER = '''
import importlib.util, json, os, signal, sys
from pathlib import Path
kit, root = map(Path, sys.argv[1:3])
spec = importlib.util.spec_from_file_location('page', kit / 'installer/web.py')
web = importlib.util.module_from_spec(spec); spec.loader.exec_module(web)
which = web.shutil.which
web.shutil.which = lambda name: which(name) or '/usr/bin/' + name
web.ETC, web.os.geteuid, web.tool = root / 'etc', lambda: 0, lambda *arguments, **options: (0, ['Plan'])
web.addresses = lambda: json.loads(os.environ['ADDRESSES'])
drop_slow = web.Server.drop_slow
def broken(self):
    if (root / 'break').exists(): raise RuntimeError('broken page')
    drop_slow(self)
web.Server.drop_slow = broken
if 'SIGNAL_IN_FORK' in os.environ:
    fork = os.fork
    def interrupted():
        pid = fork(); os.kill(os.getpid(), signal.SIGTERM); return pid
    web.os.fork = interrupted
if 'SIGNAL_AT_START' in os.environ:
    signal.pthread_sigmask(signal.SIG_BLOCK, web.STOPS); os.kill(os.getpid(), int(os.environ['SIGNAL_AT_START']))
sys.exit(web.main(sys.argv[3:]))
'''


def children(pid):
    """Without pgrep on Linux: a minimal system does not have it."""
    if not Path('/proc/self/stat').exists():
        return [*map(int, subprocess.run(['pgrep', '-P', str(pid)], capture_output=True, text=True).stdout.split())]
    found = []
    for path in Path('/proc').glob('[0-9]*/stat'):
        with contextlib.suppress(OSError):  # it ended in the meantime
            if int(path.read_text().rpartition(')')[2].split()[1]) == pid: found.append(int(path.parent.name))
    return found


@unittest.skipUnless(os.name == 'posix', 'Needs a pseudo-terminal')
class PageProcessTests(Browser, unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(); self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.temporary, self.artifacts = self.root / 'tmp', self.root / 'tmp/hakopod-bootstrap-test'
        for name in ('etc', 'tmp'): (self.root / name).mkdir()

    def open(self, *options, **environment):
        """Start the page in a terminal of its own, as a login shell would."""
        kit = self.artifacts / 'kit'
        shutil.copytree(HERE, kit / 'installer', ignore=shutil.ignore_patterns('test_*', '__pycache__'))
        (kit / 'scripts').mkdir(); (kit / 'scripts/install.sh').write_text(INSTALL)
        with socket.create_server(('127.0.0.1', 0)) as free: self.port = free.getsockname()[1]
        self.output, self.status, self.cookie = '', None, ''
        command = [sys.executable, '-c', DRIVER, str(kit), str(self.root), '--artifact-dir', str(self.artifacts), '--arch', 'amd64',
                   '--version', VERSION, '--web-port', str(self.port), *(options or ['--own-artifacts'])]
        values = {**os.environ, 'ROOT': str(self.root), 'TMPDIR': str(self.temporary), 'ADDRESSES': '["192.0.2.10"]', **environment}
        self.pid, self.terminal = pty.fork()
        if not self.pid:
            try: os.execve(sys.executable, command, values)
            finally: os._exit(127)
        self.addCleanup(self.clean)

    def clean(self):
        (self.root / 'hold').unlink(missing_ok=True)
        pids = []
        if self.status is None:  # a failed test must not leave its page open
            pids = [self.pid, *children(self.pid)]
        with contextlib.suppress(OSError, ValueError): pids += map(int, (self.root / 'pids').read_text().split())
        for pid in pids:
            with contextlib.suppress(OSError): os.kill(pid, signal.SIGKILL)
        if self.status is None: os.waitpid(self.pid, 0)
        self.hang_up()

    def hang_up(self):
        if self.terminal is not None: os.close(self.terminal); self.terminal = None

    def until(self, condition, what):
        deadline = time.monotonic() + 20
        while not condition():
            self.assertLess(time.monotonic(), deadline, what + '\n' + self.output)
            if self.terminal is not None and select.select([self.terminal], [], [], 0.05)[0]:
                with contextlib.suppress(OSError): self.output += os.read(self.terminal, 65536).decode(errors='replace')
            time.sleep(0.02)

    def says(self, text): self.until(lambda: text in self.output, 'Expected: ' + text)

    def ends(self):
        def ended():
            pid, status = os.waitpid(self.pid, os.WNOHANG) if self.status is None else (0, 0)
            if pid: self.status = os.waitstatus_to_exitcode(status)
            return self.status is not None
        self.until(ended, 'The command did not end')
        return self.status

    def unlock(self):
        self.says('Press Ctrl+C to stop.')
        self.enter(re.search(r'/#code=([0-9a-f]{32})', self.output)[1])

    def install(self):
        """Start an installation that waits; returns its process and the page's."""
        self.unlock(); (self.root / 'hold').touch()
        _, state = self.request('POST', '/api/review', ANSWERS)
        self.assertEqual(self.request('POST', '/api/install', {'review': state['review']['id']})[0].status, 200)
        self.until(lambda: (self.root / 'pids').exists() and (self.root / 'pids').read_text().endswith('\n'), 'The installation did not start')
        return map(int, (self.root / 'pids').read_text().split())

    def phase(self): return self.request('GET', '/api/state')[1]['phase']
    def nothing_left(self): return not list(self.temporary.iterdir())

    def test_installation_survives_ctrl_c_and_the_end_of_the_terminal(self):
        self.open(); install, page = self.install()
        # Three sessions: the terminal's, the page's and the installation's.
        self.assertEqual((os.getsid(install), os.getsid(page), os.getsid(self.pid)), (install, page, self.pid))
        os.write(self.terminal, b'\x03'); self.says('continues in the background')
        os.kill(page, signal.SIGHUP)
        self.hang_up(); time.sleep(0.3)
        self.assertEqual(self.phase(), 'installing')
        self.assertEqual(os.waitpid(self.pid, os.WNOHANG), (0, 0))  # still waits, to clean up if the page is killed
        os.kill(self.pid, signal.SIGKILL); self.assertEqual(self.ends(), -signal.SIGKILL)
        self.assertEqual(self.phase(), 'installing')
        self.assertTrue((self.artifacts / 'kit/scripts/install.sh').exists())
        (self.root / 'hold').unlink()
        self.until(lambda: self.phase() == 'done', 'The installation did not finish')
        self.assertEqual(self.request('POST', '/api/close', {})[0].status, 200)
        self.until(self.nothing_left, 'Files were left behind')

    def test_installation_survives_a_killed_page(self):
        self.open(); _, page = self.install()
        os.kill(page, signal.SIGKILL); self.says('The installation continues without it.')
        time.sleep(0.3); self.assertFalse(self.nothing_left())
        os.write(self.terminal, b'\x03')
        (self.root / 'hold').unlink()
        self.assertEqual(self.ends(), 128 + signal.SIGKILL)
        self.says('sudo cat /etc/hakopod/secrets/setup-token')
        self.assertTrue(json.loads((self.root / 'etc/installation.json').read_text())['completed'])
        self.assertTrue(self.nothing_left())

    def test_a_failing_page_keeps_the_files_of_a_running_installation(self):
        self.open(); self.install(); (self.root / 'break').touch(); time.sleep(1.5)
        self.assertTrue((self.artifacts / 'kit').exists())
        (self.root / 'hold').unlink()
        self.assertEqual(self.ends(), 1); self.says('broken page')
        self.assertTrue(json.loads((self.root / 'etc/installation.json').read_text())['completed'])
        self.assertTrue(self.nothing_left())

    def test_the_same_command_continues_after_a_killed_page(self):
        self.open(); _, page = self.install(); (self.root / 'fail').touch()
        os.kill(page, signal.SIGKILL); (self.root / 'hold').unlink()
        self.assertEqual(self.ends(), 128 + signal.SIGKILL)
        self.says('Run the same command again to continue.')
        self.assertTrue(self.nothing_left())
        self.hang_up(); (self.root / 'fail').unlink()
        self.open(); self.unlock()
        self.assertEqual(self.phase(), 'resume')
        self.assertEqual(self.request('POST', '/api/install', {})[0].status, 200)
        self.until(lambda: self.phase() == 'done', 'The installation did not finish')
        self.assertEqual(self.request('POST', '/api/close', {})[0].status, 200)
        self.assertEqual(self.ends(), 0)
        self.assertTrue(self.nothing_left())

    def test_every_way_to_stop_the_page_leaves_nothing_behind(self):
        def ctrl_c(): os.write(self.terminal, b'\x03')
        def stop_all(): os.killpg(self.pid, signal.SIGTERM)
        def kill_page(): os.kill(*children(self.pid), signal.SIGKILL)
        for stop, status, text in ((ctrl_c, 1, 'Hakopod was not installed'), (stop_all, 1, 'Hakopod was not installed'), (kill_page, 137, 'Run the same command again')):
            with self.subTest(stop=stop.__name__):
                self.open(); self.unlock(); stop()
                self.assertEqual(self.ends(), status); self.says(text)
                self.assertTrue(self.nothing_left()); self.hang_up()

    def test_a_signal_during_the_hand_over_removes_the_downloads(self):
        for number in web.STOPS:
            with self.subTest(number=number):
                self.open(SIGNAL_AT_START=str(int(number)))
                self.assertNotEqual(self.ends(), 0)
                self.assertNotIn('/#code=', self.output); self.assertTrue(self.nothing_left()); self.hang_up()

    def test_a_page_killed_after_the_installation_does_not_report_a_failure(self):
        self.open(); _, page = self.install(); (self.root / 'hold').unlink()
        self.until(lambda: self.phase() == 'done', 'The installation did not finish')
        self.until(lambda: not list(self.temporary.glob('hakopod-web-*/install.log')), 'The log was kept')
        os.kill(page, signal.SIGKILL)
        self.assertEqual(self.ends(), 128 + signal.SIGKILL)
        self.says('The next steps are shown above.'); self.assertNotIn('install.log', self.output)
        self.assertTrue(self.nothing_left())

    def test_quit_key_does_not_leave_the_page_without_its_terminal(self):
        self.open(); self.unlock()
        os.write(self.terminal, b'\x1c'); time.sleep(0.3)
        self.assertEqual(self.phase(), 'form')
        self.assertEqual(os.waitpid(self.pid, os.WNOHANG), (0, 0))
        os.write(self.terminal, b'\x03'); self.assertEqual(self.ends(), 1)
        self.assertTrue(self.nothing_left())

    def test_a_signal_during_the_fork_is_not_lost(self):
        self.open(SIGNAL_IN_FORK='yes')
        self.assertEqual(self.ends(), 1)
        self.says('The setup page is closed. Hakopod was not installed.')
        self.assertNotIn('Traceback', self.output)
        self.assertTrue(self.nothing_left())

    def test_missing_address_is_reported_by_the_early_check(self):
        self.open('--check', ADDRESSES='[]')
        self.assertEqual(self.ends(), 1); self.says('no IPv4 address')
        self.assertTrue(self.artifacts.exists())  # still the bootstrap's


if __name__ == '__main__': unittest.main()
