import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import modules


class PublicTCPModuleTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name).resolve()
        self.config = root / 'config.json'
        self.config.write_text(json.dumps({'deployment_mode': 'self-hosted', 'dashboard_port': 8443, 'public_tcp_ports': [465]}))
        self.env = root / 'api.env'
        self.env.write_text('HAKOPOD_APP_DOMAIN="apps.example.com"\nHAKOPOD_PUBLIC_TCP_PORTS="465"\n')
        self.chart = root / 'chart'
        self.chart.mkdir()
        (self.chart / 'Chart.yaml').write_text('name: hakopod-platform\n')
        self.commands = []
        self.status, self.changed_at = 'deployed', ''
        for target, name, value in ((modules, 'INGRESS_COPY', root / 'haproxy-settings.json'), (modules.stops, 'install', lambda: None)):
            patcher = patch.object(target, name, value); patcher.start(); self.addCleanup(patcher.stop)
        self.claims, self.ingresses = [], []
        self.live = {'maxconn': '4096', 'frontend-config-snippet': 'traffic rules'}
        self.after_helm, self.helm_fails, self.patched = None, False, None
        self.values = {'kubernetes-ingress': {'controller': {'service': {'type': 'ClusterIP', 'tcpPorts': []}}}}

    def tearDown(self):
        self.tmp.cleanup()

    def read(self, *args):
        if 'configmaps' in args: return {'items': [{'metadata': {'name': 'hakopod-tcp-port-' + str(p)}} for p in self.claims]}
        if 'ingresses' in args: return {'items': [{'metadata': {'name': 'web', 'namespace': 'shop', 'annotations': item}} for item in self.ingresses]}
        if 'deployment' in args: return {'spec': {'replicas': 2}}
        return {'data': self.live, 'metadata': {'managedFields': [{'manager': 'helm', 'time': '2999-01-01T00:00:00Z'}, {'manager': 'hakopod-server', 'time': self.changed_at}]}}

    def output(self, command, **_):
        if 'list' in command: return json.dumps([{'name': 'hakopod-ingress', 'status': self.status}] if self.status and '--all' in command else [])
        if 'history' in command: return json.dumps([{'revision': 1, 'status': 'superseded'}, {'revision': 2, 'status': 'deployed'}, {'revision': 3, 'status': self.status}])
        return json.dumps(self.values)

    def apply(self, ports, free=lambda port: True):
        def run(*args):
            self.commands.append(args)
            if 'rollback' in args: self.status, self.live = 'deployed', {'maxconn': '1024'}
            if 'upgrade' in args:
                self.uploaded = json.loads(Path(args[args.index('--values') + 1]).read_text())
                if self.after_helm is not None: self.live = self.after_helm
                if self.helm_fails: raise subprocess.CalledProcessError(1, 'helm')
            if '--patch-file' in args:
                self.patched = json.loads(Path(args[args.index('--patch-file') + 1]).read_text())
        return modules.set_public_tcp_ports(
            ports, config_path=self.config, api_env=self.env, chart=self.chart, run_command=run,
            read_json=self.read,
            port_free=free, output=self.output)

    def test_adds_ports_to_haproxy_api_and_config_together(self):
        self.apply([587, 465])
        self.assertEqual([p['port'] for p in self.uploaded['kubernetes-ingress']['controller']['service']['tcpPorts']], [465, 587])
        self.assertEqual(self.uploaded['kubernetes-ingress']['controller']['service']['type'], 'ClusterIP')
        self.assertIn('HAKOPOD_PUBLIC_TCP_PORTS="465,587"', self.env.read_text())
        self.assertIn('HAKOPOD_APP_DOMAIN="apps.example.com"', self.env.read_text())
        self.assertEqual(json.loads(self.config.read_text())['public_tcp_ports'], [465, 587])
        self.assertEqual(self.commands[-1], ('systemctl', 'restart', 'hakopod-api'))

    def test_keeps_live_haproxy_settings_and_replicas(self):
        live = dict(self.live)
        self.apply([465, 587])
        controller = self.uploaded['kubernetes-ingress']['controller']
        self.assertEqual((controller['config'], controller['replicaCount'], self.patched), (live, 2, None))
        for self.helm_fails in (False, True):
            # Helm added a default the administrator had removed, or a rollback dropped the traffic rules.
            self.live, self.after_helm = dict(live), {'maxconn': '1024', 'nbthread': '2'}
            if self.helm_fails:
                with self.assertRaises(subprocess.CalledProcessError): self.apply([465, 587, 2525])
            else: self.apply([465, 587, 993])
            self.assertEqual(self.patched, [{'op': 'add', 'path': '/data', 'value': live}])
        self.assertEqual(json.loads(self.config.read_text())['public_tcp_ports'], [465, 587, 993])

    def test_an_interrupted_helm_change_is_undone_first(self):
        live = dict(self.live); self.status = 'pending-upgrade'
        self.apply([465, 587])
        verbs = [next(verb for verb in ('rollback', 'upgrade', 'patch', 'restart') if verb in command) for command in self.commands]
        self.assertEqual(verbs, ['rollback', 'patch', 'upgrade', 'restart'])
        self.assertEqual(self.commands[0][self.commands[0].index('rollback'):][:3], ('rollback', 'hakopod-ingress', '2'))
        self.assertEqual(self.patched, [{'op': 'add', 'path': '/data', 'value': live}])
        self.assertFalse(modules.INGRESS_COPY.exists())
        self.status = ''
        with self.assertRaisesRegex(ValueError, 'HAProxy is not installed by Hakopod'): self.apply([465])

    def test_a_rate_limit_without_a_period_stops_before_any_change(self):
        for notes in ({'haproxy.org/rate-limit-requests': '7'}, {'haproxy.org/rate-limit-requests': '0', 'haproxy.org/rate-limit-period': ''},
                      {'haproxy.com/rate-limit-requests': '7', 'haproxy.org/rate-limit-period': 'soon'}):
            self.ingresses = [None, {'haproxy.org/check': 'true'}, notes]
            with self.assertRaisesRegex(ValueError, 'Nothing was changed(.|\n)*annotate ingress -n shop web haproxy.org/rate-limit-requests-'): self.apply([465, 587])
            self.assertEqual(self.commands, [])
        self.ingresses = [{'haproxy.org/rate-limit-requests': '7', 'haproxy.org/rate-limit-period': '10s'}, {'haproxy.org/rate-limit-requests': ''}]
        self.apply([465, 587])
        self.assertTrue(self.commands)

    def test_a_failed_return_names_the_command(self):
        self.status = 'pending-upgrade'
        def run(*args):
            if 'rollback' in args: raise subprocess.CalledProcessError(1, 'helm')
        with self.assertRaisesRegex(ValueError, 'Retry with: sudo /opt/hakopod/tools/helm --kubeconfig=/etc/hakopod/admin-kubeconfig -n haproxy-controller rollback hakopod-ingress 2$'):
            modules.settle_release('HAProxy', 'hakopod-ingress', 'haproxy-controller', run, self.output)

    def test_settings_of_an_interrupted_update_come_back_unless_changed_since(self):
        saved = {'maxconn': '2000', 'frontend-config-snippet': 'rules'}
        modules.INGRESS_COPY.write_text(json.dumps(saved))
        self.apply([465, 587])
        self.assertEqual(self.patched, [{'op': 'add', 'path': '/data', 'value': saved}])
        self.patched, self.changed_at = None, '2999-01-01T00:00:00Z'
        modules.INGRESS_COPY.write_text(json.dumps(saved))
        self.apply([465, 993])
        self.assertIsNone(self.patched)
        self.assertEqual(json.loads(modules.INGRESS_COPY.with_suffix('.old').read_text()), saved)

    def test_settings_saved_while_helm_runs_are_kept(self):
        self.after_helm, self.changed_at = dict(self.live, maxconn='9000'), '2999-01-01T00:00:00Z'
        self.apply([465, 587])
        self.assertIsNone(self.patched)

    def test_a_port_that_haproxy_already_opened_is_not_busy(self):
        read = self.read
        self.read = lambda *args: {'spec': {'replicas': 1, 'template': {'spec': {'containers': [{'ports': [{'hostPort': 587}]}]}}}} if 'deployment' in args else read(*args)
        self.apply([465, 587], free=lambda port: False)
        with self.assertRaisesRegex(ValueError, 'already in use.*993'): self.apply([465, 587, 993], free=lambda port: False)

    def test_refuses_to_remove_a_claimed_port(self):
        self.claims = [465]
        with self.assertRaisesRegex(ValueError, 'still claimed.*465'):
            self.apply([587])
        self.assertEqual(self.commands, [])
        self.assertEqual(json.loads(self.config.read_text())['public_tcp_ports'], [465])

    def test_refuses_busy_new_ports_and_platform_ports(self):
        with self.assertRaisesRegex(ValueError, 'already in use.*587'):
            self.apply([465, 587], free=lambda port: port != 587)
        with self.assertRaisesRegex(ValueError, 'non-platform'):
            self.apply([8443])
        self.assertEqual(self.commands, [])

    def test_unchanged_list_does_nothing(self):
        self.apply([465])
        self.assertEqual(self.commands, [])

    def test_ports_flag_only_for_public_tcp(self):
        with self.assertRaisesRegex(ValueError, 'requires --ports'):
            modules.apply_module('public-tcp')
        with self.assertRaisesRegex(ValueError, 'applies only to public-tcp'):
            modules.apply_module('storage', ports=[587])


if __name__ == '__main__':
    unittest.main()
