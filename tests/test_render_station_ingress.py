from base64 import b64decode
import contextlib
import io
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
