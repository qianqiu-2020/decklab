#!/usr/bin/env python3
"""Prepare a reviewable ingress-nginx route for one DeckLab workstation."""

import argparse
from base64 import b64encode
from ipaddress import ip_address
import json
from pathlib import Path
import re
import ssl
import tempfile

if __package__:
    from .check_station_https import CheckError, StationProbe
    from .ingress_controller_probe import check_controller_upstream
else:
    from check_station_https import CheckError, StationProbe
    from ingress_controller_probe import check_controller_upstream


DNS_LABEL = re.compile(r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?')
PEM_CERTIFICATES = re.compile(
    rb'(?:[ \t\r\n]*-----BEGIN CERTIFICATE-----\r?\n'
    rb'[a-zA-Z0-9+/=\r\n]+-----END CERTIFICATE-----[ \t\r\n]*)+'
)
CA_LIMIT = 128 * 1024
ANNOTATION = 'nginx.ingress.kubernetes.io/'


def label(value):
    if not DNS_LABEL.fullmatch(value):
        raise argparse.ArgumentTypeError('expected a DNS label of at most 63 characters')
    return value


def subdomain(value):
    if len(value) > 253 or not all(DNS_LABEL.fullmatch(part) for part in value.split('.')):
        raise argparse.ArgumentTypeError('expected a valid DNS name without wildcard, port or path')
    return value


def namespaced_pod(value):
    parts = value.split('/')
    if len(parts) != 2:
        raise argparse.ArgumentTypeError('expected controller namespace/pod')
    label(parts[0])
    subdomain(parts[1])
    return value


def hostname(value):
    value = subdomain(value.lower())
    if '.' not in value or value.rsplit('.', 1)[1].isdigit():
        raise argparse.ArgumentTypeError('expected a fully qualified DNS name')
    return value


def endpoint(value):
    try:
        address = ip_address(value)
    except ValueError:
        raise argparse.ArgumentTypeError('expected a station IPv4 or IPv6 address') from None
    if (address.is_unspecified or address.is_loopback or address.is_link_local or address.is_multicast
            or '%' in value or getattr(address, 'ipv4_mapped', None) is not None):
        raise argparse.ArgumentTypeError('expected a routable unicast station address')
    return address


def port(value):
    try:
        number = int(value)
    except ValueError:
        raise argparse.ArgumentTypeError('expected a TCP port from 1 to 65535') from None
    if not 1 <= number <= 65535:
        raise argparse.ArgumentTypeError('expected a TCP port from 1 to 65535')
    return number


def read_public_ca(path):
    with path.open('rb') as source:
        data = source.read(CA_LIMIT + 1)
    if len(data) > CA_LIMIT or not PEM_CERTIFICATES.fullmatch(data):
        raise ValueError('Upstream CA file must contain only public PEM certificates')
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    try:
        context.load_verify_locations(cadata=data.decode('ascii'))
    except ssl.SSLError:
        raise ValueError('Upstream CA file contains a malformed certificate') from None
    if not context.get_ca_certs():
        raise ValueError('Upstream CA file does not contain a certificate authority')
    return data


def station_service(options):
    if options.name[0].isdigit():
        raise ValueError('Use a Service name starting with a letter')
    return {'apiVersion': 'v1', 'kind': 'Service',
            'metadata': {'name': options.name, 'namespace': options.namespace},
            'spec': {'ipFamilies': ['IPv' + str(options.upstream_ip.version)], 'ports': [
                {'name': 'https', 'port': 443, 'protocol': 'TCP', 'targetPort': options.upstream_port}]}}


def render(options, ca):
    name = options.name
    namespace = options.namespace
    ca_name = name + '-upstream-ca'
    if options.entry_secret == ca_name:
        raise ValueError('Entry and upstream CA Secret names must differ')
    public_host = options.public_host
    origin = 'https://' + public_host
    family = 'IPv' + str(options.upstream_ip.version)
    upstream_port = options.upstream_port

    def resource(api, kind, resource_name, **metadata):
        return {'apiVersion': api, 'kind': kind, 'metadata': {'name': resource_name, 'namespace': namespace, **metadata}}

    service = station_service(options)

    backend = resource('discovery.k8s.io/v1', 'EndpointSlice', name + '-' + family.lower(), labels={
        'kubernetes.io/service-name': name, 'endpointslice.kubernetes.io/managed-by': 'decklab-operator'})
    backend.update(addressType=family, ports=[{'name': 'https', 'protocol': 'TCP', 'port': upstream_port}],
                   endpoints=[{'addresses': [str(options.upstream_ip)], 'conditions': {'ready': True}}])

    secret = resource('v1', 'Secret', ca_name)
    secret.update(type='Opaque', data={'ca.crt': b64encode(ca).decode('ascii')})

    annotations = {
        'backend-protocol': 'HTTPS',
        'proxy-ssl-server-name': 'on',
        'proxy-ssl-name': options.upstream_name,
        'proxy-ssl-secret': namespace + '/' + ca_name,
        'proxy-ssl-verify': 'on',
        'proxy-ssl-verify-depth': '3',
        'ssl-redirect': 'true',
        'enable-access-log': 'false',
        'proxy-buffering': 'off',
        'proxy-request-buffering': 'off',
        'proxy-read-timeout': '3700',
        'proxy-body-size': '0',
    }
    ingress = resource('networking.k8s.io/v1', 'Ingress', name,
                       annotations={ANNOTATION + key: value for key, value in annotations.items()})
    ingress['spec'] = {
        'ingressClassName': options.ingress_class or 'nginx',
        'tls': [{'hosts': [public_host], 'secretName': options.entry_secret}],
        'rules': [{'host': public_host, 'http': {'paths': [
            {'path': '/', 'pathType': 'Prefix', 'backend': {
                'service': {'name': name, 'port': {'name': 'https'}}}}]}}],
    }
    routes = {'public_origin': origin, 'browser_url': origin + '/', 'mcp_url': origin + '/mcp'}
    return {'apiVersion': 'v1', 'kind': 'List', 'items': [secret, service, backend, ingress]}, routes


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--namespace', required=True, type=label, help='Existing ingress namespace')
    parser.add_argument('--name', required=True, type=label, help='Unique name for this workstation route')
    parser.add_argument('--public-host', type=hostname, help='Approved organization DNS name')
    parser.add_argument('--upstream-ip', required=True, type=endpoint, help='Station IP address from the gateway network')
    parser.add_argument('--upstream-port', type=port, default=8444, help='Native station HTTPS port (default: 8444)')
    parser.add_argument('--upstream-name', type=hostname, help='DNS name verified in the station TLS certificate')
    parser.add_argument('--upstream-ca', type=Path, help='Public station CA PEM, without a private key')
    parser.add_argument('--entry-secret', type=subdomain, help='Existing ingress TLS Secret in the route namespace')
    parser.add_argument('--ingress-class', type=subdomain, help='Installed ingress-nginx class (default: nginx)')
    parser.add_argument('--output', type=Path, required=True, help='New local directory for the review files')
    parser.add_argument('--check-upstream', action='store_true',
                        help='From the gateway network, also require a trusted DeckLab authentication challenge')
    parser.add_argument('--gateway-pod', type=namespaced_pod, metavar='NAMESPACE/POD',
                        help='Verify upstream using curl inside this existing ready ingress-nginx controller')
    parser.add_argument('--kube-context', help='Explicit Kubernetes context for --gateway-pod')
    parser.add_argument('--gateway-container', type=label, help='Ingress container name (default: controller)')
    stages = parser.add_mutually_exclusive_group()
    stages.add_argument('--prepare-service', action='store_true',
                        help='Write only a selectorless Service, without an endpoint, Ingress or certificate')
    stages.add_argument('--prepared-service', type=Path, metavar='SERVICE_JSON',
                        help='Verify the prepared Service and check upstream TLS before rendering activation objects')
    options = parser.parse_args(argv)
    if bool(options.gateway_pod) != bool(options.kube_context) or options.gateway_container and not options.gateway_pod:
        parser.error('--gateway-pod and --kube-context must be specified together')
    options.gateway_container = options.gateway_container or 'controller'
    routing = {'--public-host': options.public_host, '--entry-secret': options.entry_secret,
               '--upstream-name': options.upstream_name, '--upstream-ca': options.upstream_ca}
    if options.prepare_service:
        if any(routing.values()) or options.ingress_class or options.check_upstream or options.gateway_pod:
            parser.error('--prepare-service accepts only Service inputs')
    else:
        missing = [option for option, value in routing.items() if not value]
        if missing:
            parser.error('routing requires ' + ', '.join(missing))

    output = options.output
    try:
        if options.prepare_service:
            service = station_service(options)
            output.mkdir(mode=0o700)
            (output / 'service.json').write_text(json.dumps(service, indent=2) + '\n', encoding='utf-8')
            return
        if options.prepared_service:
            with options.prepared_service.open('rb') as source:
                raw = source.read(8193)
            if len(raw) > 8192 or json.loads(raw) != station_service(options):
                raise ValueError('Prepared Service differs from requested name, namespace, port or IP family')
        ca = read_public_ca(options.upstream_ca)
        manifest, routes = render(options, ca)
        if options.gateway_pod:
            routes['upstream_receipt'] = check_controller_upstream(options, ca)
        elif options.check_upstream or options.prepared_service:
            with tempfile.TemporaryDirectory(prefix='decklab-upstream-ca-') as temporary:
                verified_ca = Path(temporary) / 'ca.pem'
                verified_ca.write_bytes(ca)
                probe = StationProbe(routes['public_origin'], verified_ca,
                                     upstream=(str(options.upstream_ip), options.upstream_port),
                                     upstream_name=options.upstream_name)
                probe.upstream_access()
            routes['upstream_receipt'] = {'leaf_sha256': probe.leaf_sha256, 'http_status': 401}
        filename = 'ingress.json'
        if options.prepared_service:
            manifest['items'] = [item for item in manifest['items'] if item['kind'] != 'Service']
            filename = 'activate.json'
        output.mkdir(mode=0o700)
        (output / filename).write_text(json.dumps(manifest, indent=2) + '\n', encoding='utf-8')
        (output / 'station.env').write_text('DECKLAB_PUBLIC_ORIGIN=' + routes['public_origin'] + '\n', encoding='ascii')
        (output / 'routes.json').write_text(json.dumps(routes, indent=2) + '\n', encoding='utf-8')
    except FileExistsError:
        parser.exit(1, 'Choose a new output directory; existing review files were preserved.\n')
    except ssl.SSLCertVerificationError:
        parser.exit(1, 'Station certificate or hostname did not verify. No route files were written.\n')
    except (OSError, ValueError, CheckError) as error:
        parser.exit(1, f'{error}\n')


if __name__ == '__main__':
    main()
