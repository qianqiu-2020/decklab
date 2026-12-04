from base64 import b64decode
import contextlib
import io
import hashlib
import ssl
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from tools import render_station_ingress
from tools.check_station_https import CheckError


ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / 'tools/render_station_ingress.py'
CA = ROOT / 'tests/fixtures/backend-tls/certificate.pem'
PUBLIC = 'https://station.example.test'


def arguments(output, **overrides):
    values = {'namespace': 'stations', 'name': 'station-one', 'public-host': 'Station.Example.Test',
              'upstream-ip': '192.0.2.22', 'upstream-name': 'station-node.example.test',
              'upstream-ca': CA, 'entry-secret': 'existing-ingress.secret', 'output': output}
    values.update(overrides)
    return [item for key, value in values.items() for item in ('--' + key, str(value))]


def cli(output, **options):
    return subprocess.run([sys.executable, str(TOOL), *arguments(output, **options)],
                          capture_output=True, text=True, timeout=10)


class StationIngressTests(unittest.TestCase):
    def test_generates_separate_ca_and_entry_secret_for_one_origin(self):
        with tempfile.TemporaryDirectory() as folder:
            output = Path(folder) / 'new'
            result = cli(output)
            self.assertEqual(result.returncode, 0, result.stderr)
            manifest = json.loads((output / 'ingress.json').read_text())
            self.assertEqual(manifest['kind'], 'List')
            ca, service, endpoints, ingress = manifest['items']
            self.assertEqual([row['kind'] for row in manifest['items']], ['Secret', 'Service', 'EndpointSlice', 'Ingress'])
            self.assertTrue(all(row['metadata']['namespace'] == 'stations' for row in manifest['items']))
            self.assertEqual(list(ca['data']), ['ca.crt'])
            self.assertEqual(b64decode(ca['data']['ca.crt']), CA.read_bytes())
            self.assertEqual(service['spec'], {'ipFamilies': ['IPv4'], 'ports': [
                {'name': 'https', 'port': 443, 'targetPort': 8444, 'protocol': 'TCP'}]})
            self.assertEqual(endpoints['metadata']['labels']['kubernetes.io/service-name'], service['metadata']['name'])
            self.assertEqual(endpoints['endpoints'][0]['addresses'], ['192.0.2.22'])
            self.assertEqual(endpoints['ports'][0]['port'], service['spec']['ports'][0]['targetPort'])
            annotations = ingress['metadata']['annotations']
            self.assertEqual(annotations['nginx.ingress.kubernetes.io/proxy-ssl-verify'], 'on')
            self.assertEqual(annotations['nginx.ingress.kubernetes.io/proxy-ssl-secret'], 'stations/station-one-upstream-ca')
            self.assertEqual(annotations['nginx.ingress.kubernetes.io/proxy-ssl-name'], 'station-node.example.test')
            self.assertEqual(annotations['nginx.ingress.kubernetes.io/enable-access-log'], 'false')
            self.assertEqual(annotations['nginx.ingress.kubernetes.io/proxy-buffering'], 'off')
            self.assertEqual(annotations['nginx.ingress.kubernetes.io/proxy-request-buffering'], 'off')
            self.assertEqual(ingress['spec']['tls'], [{'hosts': ['station.example.test'], 'secretName': 'existing-ingress.secret'}])
            self.assertEqual(ingress['spec']['rules'][0]['host'], ingress['spec']['tls'][0]['hosts'][0])
            self.assertEqual(ingress['spec']['rules'][0]['http']['paths'][0]['backend']['service'],
                             {'name': service['metadata']['name'], 'port': {'name': 'https'}})
            self.assertEqual((output / 'station.env').read_text(), f'DECKLAB_PUBLIC_ORIGIN={PUBLIC}\n')
            self.assertEqual(json.loads((output / 'routes.json').read_text()), {
                'public_origin': PUBLIC, 'browser_url': PUBLIC + '/', 'mcp_url': PUBLIC + '/mcp'})
            self.assertNotEqual(cli(output, **{'upstream-ip': '192.0.2.23'}).returncode, 0)
            self.assertEqual(json.loads((output / 'ingress.json').read_text()), manifest)

    def test_static_gateways_disable_workstation_access_logs(self):
        ingress = ROOT / 'packaging/kubernetes/station-https/ingress-nginx.yaml.example'
        nginx = ROOT / 'packaging/nginx/station-https.conf.example'
        self.assertIn('nginx.ingress.kubernetes.io/enable-access-log: "false"', ingress.read_text())
        self.assertRegex(nginx.read_text(), r'server\s*\{[^}]*\baccess_log\s+off;')

    def test_prepare_service_has_no_routing_metadata_and_needs_no_dns_or_ca(self):
        with tempfile.TemporaryDirectory() as folder:
            output = Path(folder) / 'staged'
            args = ['--prepare-service', '--namespace', 'stations', '--name', 'station-one',
                    '--upstream-ip', '192.0.2.22', '--output', str(output)]
            render_station_ingress.main(args)
            self.assertEqual([path.name for path in output.iterdir()], ['service.json'])
            service = json.loads((output / 'service.json').read_text())
            self.assertEqual(service['kind'], 'Service')
            self.assertNotIn('selector', service['spec'])
            self.assertNotIn('192.0.2.22', str(service))
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                render_station_ingress.main([*args, '--public-host', 'station.example.test'])

    def test_activate_checks_prepared_service_and_live_upstream_before_writing(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(render_station_ingress, 'StationProbe') as probe:
            staged = Path(folder) / 'staged'
            output = Path(folder) / 'activate'
            render_station_ingress.main(['--prepare-service', '--namespace', 'stations', '--name', 'station-one',
                '--upstream-ip', '192.0.2.22', '--output', str(staged)])
            path = staged / 'service.json'
            for invalid in ({'name':'other'}, {'namespace':'different'}, {'upstream-port':443},
                            {'upstream-ip':'2001:db8::21'}):
                with self.subTest(invalid=invalid), contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                    render_station_ingress.main([*arguments(output, **invalid), '--prepared-service', str(path)])
            self.assertFalse(output.exists())
            probe.assert_not_called()
            argv = [*arguments(output), '--prepared-service', str(path)]
            probe.return_value.upstream_access.side_effect = CheckError('wrong challenge')
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                render_station_ingress.main(argv)
            self.assertFalse(output.exists())
            probe.return_value.upstream_access.side_effect = None
            probe.return_value.leaf_sha256 = 'a' * 64
            render_station_ingress.main(argv)
            result = json.loads((output / 'activate.json').read_text())
            self.assertEqual([obj['kind'] for obj in result['items']], ['Secret','EndpointSlice','Ingress'])
            self.assertEqual(result['items'][-1]['spec']['rules'][0]['http']['paths'][0]['backend']['service']['name'],
                             json.loads(path.read_text())['metadata']['name'])
            self.assertEqual(json.loads((output / 'routes.json').read_text())['upstream_receipt']['http_status'], 401)
            self.assertFalse((output / 'ingress.json').exists())

    def test_gateway_probe_requires_ready_controller_and_exact_station_challenge(self):
        record = {'metadata':{'name':'ingress-a','uid':'one',
            'labels':{'app.kubernetes.io/name':'ingress-nginx','app.kubernetes.io/component':'controller'}},
            'status':{'phase':'Running','podIP':'192.0.2.7','hostIP':'192.0.2.8',
                      'conditions':[{'type':'Ready','status':'True'}],
                      'containerStatuses':[{'name':'controller','ready':True}]}}
        with tempfile.TemporaryDirectory() as folder:
            output = Path(folder) / 'activate'
            args = [*arguments(output), '--kube-context','test-cluster','--gateway-pod','gateways/ingress-a']
            ca = CA.read_bytes()
            state = {'actions':[], 'case': 'not-ready'}
            def kube(command, **kwargs):
                self.assertIn('--context=test-cluster', command)
                self.assertIn('gateways', command)
                if 'exec' not in command:
                    payload = json.loads(json.dumps(record))
                    if state['case'] == 'not-ready':
                        payload['status']['conditions'][0]['status'] = 'False'
                    if state['case'] == 'replaced' and state['actions']:
                        payload['metadata']['uid'] = 'two'
                    state['actions'].append('get')
                    return subprocess.CompletedProcess(command, 0, json.dumps(payload).encode())
                self.assertEqual(kwargs['input'], ca)
                self.assertIn('station-node.example.test:8444:192.0.2.22', command)
                self.assertIn('Host: station.example.test', command)
                self.assertIn('/dev/stdin', command)
                self.assertIn('/proc/self/fd', command)
                self.assertNotIn('--insecure', command)
                self.assertFalse(any('Authorization' in item for item in command))
                state['actions'].append('exec')
                if state['case'] == 'untrusted':
                    return subprocess.CompletedProcess(command, 60, b'')
                marker = command[command.index('--write-out') + 1].partition('%{response_code}')[0].encode()
                challenge = b'Bearer realm="example fleet"' if state['case'] == 'wrong-service' else b'Basic realm="decklab"'
                payload = b'{"code":"unauthorized"}' + marker + b'401\n' + challenge + b'\n0\n' + ca
                return subprocess.CompletedProcess(command, 0, payload)
            with patch('tools.ingress_controller_probe.subprocess.run', side_effect=kube):
                for case, calls in [('not-ready',['get']),('untrusted',['get','exec']),
                                    ('wrong-service',['get','exec']),('replaced',['get','exec','get'])]:
                    state.update(case=case, actions=[])
                    with self.subTest(case=case), contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                        render_station_ingress.main(args)
                    self.assertEqual(state['actions'], calls)
                    self.assertFalse(output.exists())
                state.update(case='valid',actions=[])
                render_station_ingress.main(args)
            receipt = json.loads((output / 'routes.json').read_text())['upstream_receipt']
            self.assertEqual(receipt['leaf_sha256'], hashlib.sha256(ssl.PEM_cert_to_DER_cert(ca.decode())).hexdigest())
            self.assertEqual(receipt['http_status'], 401)
            self.assertEqual(receipt['controller']['pod_uid'], 'one')
            self.assertEqual((output / 'station.env').read_text(), f'DECKLAB_PUBLIC_ORIGIN={PUBLIC}\n')

    def test_preserves_ipv6_family(self):
        with tempfile.TemporaryDirectory() as folder:
            output = Path(folder) / 'new'
            result = cli(output, **{'upstream-ip': '2001:db8::21', 'upstream-port': 9443})
            self.assertEqual(result.returncode, 0, result.stderr)
            _, service, endpoints, _ = json.loads((output / 'ingress.json').read_text())['items']
            self.assertEqual(service['spec']['ipFamilies'], ['IPv6'])
            self.assertEqual(endpoints['addressType'], 'IPv6')
            self.assertEqual(endpoints['endpoints'][0]['addresses'], ['2001:db8::21'])
            self.assertEqual(endpoints['ports'][0]['port'], 9443)

    def test_rejects_private_pem_and_invalid_routing_identity(self):
        with tempfile.TemporaryDirectory() as folder:
            base = Path(folder)
            output = base / 'new'
            private = base / 'ca.pem'
            private.write_bytes(CA.read_bytes() + b'\n' + CA.with_name('public-test-key.pem').read_bytes())
            for invalid in ({'upstream-ca': private}, {'upstream-ip': '127.0.0.1'}, {'upstream-ip': 'fe80::1%eth0'},
                            {'public-host': 'https://station.example.test/path'}, {'public-host': '*.example.test'},
                            {'entry-secret': 'station-one-upstream-ca'}):
                with self.subTest(invalid=invalid):
                    self.assertNotEqual(cli(output, **invalid).returncode, 0)
                    self.assertFalse(output.exists())

    def test_live_probe_must_verify_the_same_rendered_ca(self):
        with tempfile.TemporaryDirectory() as folder:
            output = Path(folder) / 'new'
            with patch.object(render_station_ingress, 'StationProbe') as probe:
                probe.return_value.upstream_access.side_effect = CheckError('not the expected 401')
                with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                    render_station_ingress.main([*arguments(output), '--check-upstream'])
                self.assertFalse(output.exists())

                def verified():
                    verify_ca = probe.call_args.args[1]
                    self.assertEqual(verify_ca.read_bytes(), CA.read_bytes())
                    self.assertEqual(probe.call_args.kwargs, {
                        'upstream': ('192.0.2.22', 8444), 'upstream_name': 'station-node.example.test'})

                probe.return_value.upstream_access.side_effect = verified
                probe.return_value.leaf_sha256 = 'f' * 64
                render_station_ingress.main([*arguments(output), '--check-upstream'])
            self.assertEqual(json.loads((output / 'routes.json').read_text())['upstream_receipt'],
                             {'leaf_sha256': 'f' * 64, 'http_status': 401})


if __name__ == '__main__':
    unittest.main()
