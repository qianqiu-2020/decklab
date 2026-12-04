#!/usr/bin/env python3
"""Render the two authenticated ingress-nginx routes for one outbound workstation."""
import argparse
from base64 import b64decode
from hashlib import sha256
import json
from pathlib import Path
import re
import ssl
from urllib.parse import quote

if __package__:
    from .render_station_ingress import hostname, label, subdomain
else:
    from render_station_ingress import hostname, label, subdomain

ASSETS = Path(__file__).resolve().parents[1] / 'packaging' / 'station-relay'
IMAGE = re.compile(r'[a-z0-9][a-z0-9.:-]*/[a-z0-9][a-z0-9._/-]*@sha256:[0-9a-f]{64}')
ANNOTATION = 'nginx.ingress.kubernetes.io/'
SECRETS = ('entry_tls_secret', 'reader_ingress_identity', 'connector_ingress_identity',
           'station_client_ca', 'backend_tls_secret', 'ingress_client_ca')
INGRESS_LEAVES = ('reader_ingress_leaf', 'connector_ingress_leaf')


def ingress_leaf(value):
    lines = value.strip().splitlines()
    if len(lines) < 3 or lines[0] != '-----BEGIN CERTIFICATE-----' or lines[-1] != '-----END CERTIFICATE-----':
        raise ValueError('Supply one public ingress leaf certificate per role')
    try:
        der = b64decode(''.join(lines[1:-1]), validate=True)
    except ValueError:
        raise ValueError('Invalid ingress leaf certificate PEM') from None
    if not der.startswith(b'\x30'):
        raise ValueError('Invalid ingress leaf certificate DER')
    # Compare exactly what Nginx derives from the TLS peer, including canonical PEM wrapping.
    escaped = quote(ssl.DER_cert_to_PEM_cert(der), safe='')
    if len(escaped) > 3500:
        raise ValueError('Ingress leaf certificate is too long for the Nginx directive')
    return escaped


def validate(data):
    keys = {'namespace', 'name', 'ingress_class', 'public_host', 'connector_host',
            'backend_tls_name', 'relay_image', 'nginx_image', 'station_leaf_sha256', *SECRETS}
    if (not isinstance(data, dict) or not keys <= data.keys() <= keys | {'node_arch', *INGRESS_LEAVES}
            or not all(isinstance(v, str) for v in data.values())):
        raise ValueError('Supply the string settings from overlay.example.json and any documented optional settings')
    if 'node_arch' in data:
        label(data['node_arch'])
    for key in ('namespace', 'name'):
        label(data[key])
    if not re.fullmatch(r'[a-z][a-z0-9-]{0,41}[a-z0-9]|[a-z]', data['name']):
        raise ValueError('Use a service name beginning with a letter and at most 43 characters')
    names = set()
    for key in ('public_host', 'connector_host', 'backend_tls_name'):
        name = hostname(data[key])
        if data[key] != name:
            raise ValueError(f'{key} must be a lowercase DNS name')
        names.add(name)
    if len(names) != 3:
        raise ValueError('Provide distinct public, connector and backend server names')
    for key in (*SECRETS, 'ingress_class'):
        subdomain(data[key])
    if len({data[key] for key in SECRETS}) != len(SECRETS):
        raise ValueError('Supply dedicated Secrets for each trust role')
    for key in ('relay_image', 'nginx_image'):
        if not IMAGE.fullmatch(data[key]):
            raise ValueError(f'{key} must reference an approved registry image by sha256 digest')
    if not re.fullmatch('[0-9a-fA-F]{64}', data['station_leaf_sha256']):
        raise ValueError('Supply the SHA-256 of the enrolled station client certificate (DER)')
    leaves = {key: ingress_leaf(data[key]) for key in INGRESS_LEAVES if key in data}
    if leaves and len(set(leaves.values())) != 2:
        raise ValueError('Supply two distinct ingress leaf certificates together')
    return leaves


def ingress_config(data, role):
    connector = role == 'connector'
    name = data['name'] + '-' + role
    host = data['connector_host' if connector else 'public_host']
    namespace = data['namespace']
    identity = data[role + '_ingress_identity']
    annotations = {
        'backend-protocol': 'HTTPS', 'proxy-ssl-secret': namespace + '/' + identity,
        'proxy-ssl-server-name': 'on', 'proxy-ssl-name': data['backend_tls_name'],
        'proxy-ssl-verify': 'on', 'proxy-ssl-verify-depth': '3', 'ssl-redirect': 'true',
        'proxy-buffering': 'off', 'proxy-request-buffering': 'off', 'proxy-read-timeout': '90',
        'proxy-send-timeout': '90', 'proxy-body-size': '16k', 'enable-access-log': 'false',
    }
    if connector:
        annotations.update({
            'auth-tls-secret': namespace + '/' + data['station_client_ca'], 'auth-tls-verify-client': 'on',
            'auth-tls-verify-depth': '3', 'auth-tls-pass-certificate-to-upstream': 'true',
        })
    paths = ([('/__station/read-link', 'Exact'), ('/__station/flow', 'Prefix')]
             if connector else [('/', 'Prefix')])
    return {
        'apiVersion': 'networking.k8s.io/v1', 'kind': 'Ingress',
        'metadata': {'name': name, 'namespace': namespace,
                     'annotations': {ANNOTATION + k: v for k, v in annotations.items()}},
        'spec': {'ingressClassName': data['ingress_class'],
                 'tls': [{'hosts': [host], 'secretName': data['entry_tls_secret']}],
                 'rules': [{'host': host, 'http': {'paths': [
                     {'path': path, 'pathType': kind,
                      'backend': {'service': {'name': name, 'port': {'name': 'https'}}}}
                     for path, kind in paths]}}]},
    }


def render(data):
    leaves = validate(data)
    namespace, name = data['namespace'], data['name']
    labels = {'app.kubernetes.io/name': 'decklab-station-relay', 'app.kubernetes.io/instance': name}
    conf = (ASSETS / 'nginx.conf.in').read_text(encoding='utf-8')
    conf = conf.replace('@PUBLIC_HOST@', data['public_host']).replace('@CONNECTOR_HOST@', data['connector_host'])
    for key in INGRESS_LEAVES:
        check = f'    if ($ssl_client_escaped_cert != "{leaves[key]}") {{ return 403; }}\n' if key in leaves else ''
        conf = conf.replace(f'    @{key.upper()}_CHECK@\n', check)
    # A mounted ConfigMap update does not reload the running Nginx process.
    config_sha256 = sha256(conf.encode('utf-8')).hexdigest()
    pod_metadata = {'labels': labels, 'annotations': {'decklab-nginx-config-sha256': config_sha256}}

    def object_(api, kind, suffix, **fields):
        return {'apiVersion': api, 'kind': kind, 'metadata': {
            'namespace': namespace, 'name': name + suffix, 'labels': labels}, **fields}

    hardening = {'runAsNonRoot': True, 'readOnlyRootFilesystem': True, 'allowPrivilegeEscalation': False,
                 'capabilities': {'drop': ['ALL']}}
    sockets = {'name': 'sockets', 'mountPath': '/run/decklab-relay'}
    broker = {'name': 'broker', 'image': data['relay_image'], 'args': ['broker'],
              'env': [{'name': 'DECKLAB_RELAY_PUBLIC_ORIGIN', 'value': 'https://' + data['public_host']},
                      {'name': 'DECKLAB_CONNECTOR_LEAF_SHA256', 'value': data['station_leaf_sha256'].lower()}],
              'securityContext': hardening, 'volumeMounts': [sockets],
              'resources': {'requests': {'cpu': '25m', 'memory': '64Mi'},
                            'limits': {'cpu': '1', 'memory': '256Mi'}}}
    front = {'name': 'front', 'image': data['nginx_image'], 'command': ['nginx'],
             'args': ['-g', 'daemon off;', '-c', '/etc/relay/nginx.conf'], 'securityContext': hardening,
             'ports': [{'name': 'reader', 'containerPort': 8445}, {'name': 'connector', 'containerPort': 8446}],
             'volumeMounts': [sockets, {'name': 'temp', 'mountPath': '/tmp'},
                              {'name': 'config', 'mountPath': '/etc/relay', 'readOnly': True},
                              {'name': 'tls', 'mountPath': '/tls', 'readOnly': True},
                              {'name': 'ingress-ca', 'mountPath': '/ingress-ca', 'readOnly': True}],
             'resources': {'requests': {'cpu': '10m', 'memory': '16Mi'},
                           'limits': {'cpu': '1', 'memory': '64Mi'}}}
    # A single replica owns a station's live connection and both Unix sockets.
    volumes = [{'name': 'sockets', 'emptyDir': {'sizeLimit': '4Mi'}},
               {'name': 'temp', 'emptyDir': {'sizeLimit': '8Mi'}},
               {'name': 'config', 'configMap': {'name': name + '-front'}},
               {'name': 'tls', 'secret': {'secretName': data['backend_tls_secret'], 'defaultMode': 0o440}},
               {'name': 'ingress-ca', 'secret': {'secretName': data['ingress_client_ca'], 'defaultMode': 0o440}}]
    pod = {'automountServiceAccountToken': False, 'securityContext': {'runAsNonRoot': True,
           'runAsUser': 65532, 'runAsGroup': 65532, 'fsGroup': 65532, 'seccompProfile': {'type': 'RuntimeDefault'}},
           'containers': [broker, front], 'volumes': volumes}
    if 'node_arch' in data:
        pod['nodeSelector'] = {'kubernetes.io/arch': data['node_arch']}
    manifests = [object_('v1', 'ConfigMap', '-front', data={'nginx.conf': conf}),
                 object_('apps/v1', 'Deployment', '', spec={'replicas': 1, 'strategy': {'type': 'Recreate'},
                         'selector': {'matchLabels': labels}, 'template': {'metadata': pod_metadata, 'spec': pod}})]
    for role in ('reader', 'connector'):
        manifests.append(object_('v1', 'Service', '-' + role, spec={'type': 'ClusterIP', 'selector': labels,
                         'ports': [{'name': 'https', 'port': 443, 'targetPort': role}]}))
    manifests.extend(ingress_config(data, role) for role in ('reader', 'connector'))
    return {'apiVersion': 'v1', 'kind': 'List', 'items': manifests}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('overlay', type=Path)
    parser.add_argument('--output', type=Path, required=True, help='New directory for offline review')
    args = parser.parse_args()
    try:
        data = json.loads(args.overlay.read_text(encoding='utf-8'))
        manifest = render(data)
        args.output.mkdir(mode=0o700)
        (args.output / 'kubernetes.json').write_text(json.dumps(manifest, indent=2) + '\n', encoding='utf-8')
        values = {
            'DECKLAB_RELAY_PUBLIC_ORIGIN': 'https://' + data['public_host'],
            'DECKLAB_RELAY_ENROLL_ORIGIN': 'https://' + data['connector_host'],
            'DECKLAB_RELAY_ENROLL_CA': '/etc/decklab-relay/organization-ca.pem',
            'DECKLAB_RELAY_CLIENT_CERT': '/etc/decklab-relay/station.pem',
            'DECKLAB_RELAY_CLIENT_KEY': '/etc/decklab-relay/station.key',
            'DECKLAB_RELAY_NATIVE_ORIGIN': 'https://127.0.0.1:8444',
            'DECKLAB_RELAY_NATIVE_CA': '/etc/decklab-relay/native-ca.pem',
        }
        (args.output / 'station.env').write_text(''.join(f'{k}={v}\n' for k, v in values.items()), encoding='ascii')
    except (argparse.ArgumentTypeError, OSError, ValueError) as exc:
        parser.exit(1, f'{exc}\n')


if __name__ == '__main__':
    main()
