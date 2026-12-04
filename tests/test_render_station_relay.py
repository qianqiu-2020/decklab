import argparse
import json
import unittest

from tools import render_station_relay as relay


class StationRelayManifestTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.overlay = json.loads((relay.ASSETS / 'overlay.example.json').read_text(encoding='utf-8'))
        cls.overlay.update(relay_image='registry.example.test/relay@sha256:' + '1' * 64,
                           nginx_image='registry.example.test/nginx@sha256:' + '2' * 64,
                           station_leaf_sha256='ab' * 32)

    def test_workload_has_two_tls_ports_and_only_broker_shares_the_unix_socket_volume(self):
        items = relay.render(self.overlay)['items']
        self.assertEqual([obj['kind'] for obj in items],
                         ['ConfigMap', 'Deployment', 'Service', 'Service', 'Ingress', 'Ingress'])
        spec = items[1]['spec']
        self.assertEqual(spec['replicas'], 1)
        self.assertEqual(spec['strategy']['type'], 'Recreate')
        pod = spec['template']['spec']
        self.assertFalse(pod['automountServiceAccountToken'])
        self.assertNotIn('hostNetwork', pod)
        broker, front = pod['containers']
        self.assertEqual([v['name'] for v in broker['volumeMounts']], ['sockets'])
        self.assertEqual([(p['name'], p['containerPort']) for p in front['ports']],
                         [('reader', 8445), ('connector', 8446)])
        self.assertTrue(all(c['securityContext']['capabilities']['drop'] == ['ALL'] for c in (broker, front)))
        self.assertEqual([o['spec']['ports'][0]['targetPort'] for o in items[2:4]], ['reader', 'connector'])

    def test_pins_the_workload_to_the_architecture_of_its_images_when_requested(self):
        for arch in ('amd64', 'riscv64'):
            with self.subTest(arch=arch):
                pod = relay.render(dict(self.overlay, node_arch=arch))['items'][1]['spec']['template']['spec']
                self.assertEqual(pod['nodeSelector'], {'kubernetes.io/arch': arch})

    def test_without_an_architecture_leaves_the_default_scheduler_behavior(self):
        overlay = {key: value for key, value in self.overlay.items() if key != 'node_arch'}
        pod = relay.render(overlay)['items'][1]['spec']['template']['spec']
        self.assertNotIn('nodeSelector', pod)

    def test_rejects_unusable_node_architecture_values(self):
        for arch in ('linux/amd64', '', 'AMD64'):
            with self.subTest(arch=arch), self.assertRaises(argparse.ArgumentTypeError):
                relay.render(dict(self.overlay, node_arch=arch))

    def test_ingress_hosts_use_independent_client_trust_and_connector_only_routes(self):
        reader, enroll = relay.render(self.overlay)['items'][-2:]
        for ingress, identity in ((reader, 'reader_ingress_identity'), (enroll, 'connector_ingress_identity')):
            annotations = ingress['metadata']['annotations']
            self.assertEqual(annotations[relay.ANNOTATION + 'proxy-ssl-verify'], 'on')
            self.assertEqual(annotations[relay.ANNOTATION + 'proxy-ssl-secret'],
                             self.overlay['namespace'] + '/' + self.overlay[identity])
            self.assertEqual(annotations[relay.ANNOTATION + 'enable-access-log'], 'false')
        self.assertNotIn(relay.ANNOTATION + 'auth-tls-pass-certificate-to-upstream', reader['metadata']['annotations'])
        self.assertEqual(enroll['metadata']['annotations'][relay.ANNOTATION + 'auth-tls-verify-client'], 'on')
        self.assertEqual([p['path'] for p in enroll['spec']['rules'][0]['http']['paths']],
                         ['/__station/read-link', '/__station/flow'])
        self.assertNotEqual(reader['spec']['rules'][0]['host'], enroll['spec']['rules'][0]['host'])

    def test_reject_colliding_hosts_trust_material_and_unpinned_images(self):
        for key, bad in (('connector_host', self.overlay['public_host']), ('backend_tls_name', self.overlay['public_host']),
                         ('reader_ingress_identity', self.overlay['connector_ingress_identity']),
                         ('relay_image', 'registry.example.test/relay:latest'), ('station_leaf_sha256', 'ab' * 31)):
            with self.subTest(key=key), self.assertRaises(ValueError):
                relay.render(dict(self.overlay, **{key: bad}))
        with self.assertRaises(ValueError):
            relay.render(dict(self.overlay, private_key='example'))

    def test_nginx_rejects_cross_role_and_only_forwards_proxy_established_identity(self):
        conf = relay.render(self.overlay)['items'][0]['data']['nginx.conf']
        self.assertNotIn('@PUBLIC_HOST@', conf)
        reader, enroll = conf.split('listen 8446 ssl;')
        self.assertIn('ssl_client_certificate /ingress-ca/reader.crt;', reader)
        self.assertIn('location ^~ /__station/ { return 404; }', reader)
        self.assertIn('proxy_pass_request_headers off;', reader)
        self.assertNotIn('X-DeckLab-Connector-Cert', reader)
        self.assertIn('ssl_client_certificate /ingress-ca/connector.crt;', enroll)
        self.assertIn('proxy_pass_request_headers off;', enroll)
        self.assertIn('proxy_set_header X-DeckLab-Connector-Cert $http_ssl_client_cert;', enroll)
        self.assertIn('location / { return 404; }', enroll)


if __name__ == '__main__':
    unittest.main()
