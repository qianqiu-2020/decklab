"""Check an installed Windows station alongside a separate TLS proxy on the same port."""

import argparse
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import ssl
import subprocess
from urllib.request import HTTPSHandler, ProxyHandler, Request, build_opener


DIRECT = '127.0.0.1'
PROXY = '127.0.0.2'


def health(address, port, authority, authorization):
    # The station issuer can include a key. Read only its certificate.
    certificate, mark, _ = authority.read_text(encoding='ascii').partition('-----END CERTIFICATE-----')
    if not mark:
        raise ValueError('missing test root certificate')
    context = ssl.create_default_context(cadata=certificate + mark + '\n')
    client = build_opener(ProxyHandler({}), HTTPSHandler(context=context))
    request = Request(f'https://{address}:{port}/healthz', headers={'Authorization': authorization})
    with client.open(request, timeout=4) as reply:
        return json.load(reply)


def serve(directory, station_ca):
    class Proxy(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path != '/healthz':
                self.send_error(404)
                return
            try:
                result = health(DIRECT, server.server_port, station_ca, self.headers.get('Authorization', ''))
            except (OSError, ValueError):
                self.send_error(502)
                return
            body = json.dumps(result).encode('utf-8')
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *_):
            pass

    certificate, key = directory / 'issuer.pem', directory / 'proxy.key'
    options = directory / 'proxy.cnf'
    options.write_text('[req]\ndistinguished_name=dn\n[dn]\n', encoding='ascii')
    # Keep a fresh key for every test without a variable RSA prime search on the runner.
    subprocess.run(['openssl', 'req', '-config', options, '-batch', '-new', '-x509', '-nodes', '-days', '2',
                    '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1',
                    '-subj', '/CN=DeckLab test proxy', '-addext', 'subjectAltName=IP:' + PROXY,
                    '-keyout', key, '-out', certificate], check=True, timeout=10)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(certificate, key)
    with HTTPServer((PROXY, 0), Proxy) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        ready = directory / 'listening.tmp'
        ready.write_text(str(server.server_port), encoding='ascii')
        ready.replace(directory / 'listening-port')
        server.timeout = 0.25
        while not (directory / 'stop-proxy').exists():
            server.handle_request()


def check(directory, station_ca, version, pid):
    port = int((directory / 'listening-port').read_text(encoding='ascii'))
    authorization = 'Bearer ' + os.environ['DECKLAB_TEST_HTTPS_PASSWORD']
    for address, authority in ((DIRECT, station_ca), (PROXY, directory / 'issuer.pem')):
        status = health(address, port, authority, authorization)
        if status.get('version') != version or status.get('pid') != pid or status.get('role') != 'control':
            raise ValueError(f'HTTPS {address} did not reach the expected DeckLab process')
    print(f'PASS: Windows DeckLab and independent TLS proxy both serve trusted HTTPS on port {port}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', type=Path)
    parser.add_argument('station_ca', type=Path)
    parser.add_argument('--check', nargs=2, metavar=('VERSION', 'PID'))
    args = parser.parse_args()
    if args.check:
        check(args.directory, args.station_ca, args.check[0], int(args.check[1]))
    else:
        serve(args.directory, args.station_ca)


if __name__ == '__main__':
    main()
