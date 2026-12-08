"""Start a DeckLab resource center or provision a project from its host."""
import argparse
import ipaddress
import json
import os
import ssl

from . import __version__
from .http import FleetHTTP
from .store import FleetError, FleetStore


def main():
    parser = argparse.ArgumentParser(prog='python3 -m decklab_fleet')
    parser.add_argument('--version', action='version', version=__version__)
    parser.add_argument('--db', required=True, help='private SQLite database path')
    sub = parser.add_subparsers(dest='command', required=True)
    project = sub.add_parser('project-token', help='issue a project credential')
    project.add_argument('project')
    invite = sub.add_parser('invite', help='issue a single-use 15-minute station registration code')
    invite.add_argument('project')
    invite.add_argument('--pool', choices=('personal', 'rack'), default='personal')
    sub.add_parser('nodes', help='list all registered nodes in a project').add_argument('project')
    sub.add_parser('list-tokens', help='list project credential IDs').add_argument('project')
    revoke = sub.add_parser('revoke-token', help='revoke a project credential by its ID')
    revoke.add_argument('project')
    revoke.add_argument('token_id')
    sub.add_parser('revoke-node', help='retire a node and fence uncertain allocations').add_argument('node_id')
    addresses = sub.add_parser('station-certificate-addresses', help='assign the IP addresses and DNS names of one node')
    addresses.add_argument('node_id')
    addresses.add_argument('address', nargs='*', help='preferred public address first, no addresses removes the assignment')
    resolve = sub.add_parser('resolve-allocation', help='record verified physical recovery of a retired node')
    resolve.add_argument('allocation_id')
    resolve.add_argument('--stopped', action='store_true', required=True)
    resolve.add_argument('--reason', required=True, help='evidence that the original execution stopped')
    serve = sub.add_parser('serve', help='serve the center HTTP API, MCP, and Web UI')
    serve.add_argument('--bind', default='127.0.0.1')
    serve.add_argument('--port', type=int, default=8900)
    serve.add_argument('--cert')
    serve.add_argument('--key')
    serve.add_argument('--public-origin', help='external HTTPS origin used in station and client settings')
    serve.add_argument('--station-ca-chain', default=os.getenv('DECKLAB_STATION_CA_CHAIN'),
                       help='PEM issuing CA, followed by any parent CAs and the trust root')
    serve.add_argument('--station-ca-key', default=os.getenv('DECKLAB_STATION_CA_KEY'))
    serve.add_argument('--station-ca-ip-range', action='append', default=os.getenv('DECKLAB_STATION_CA_IP_RANGES', '').split(),
                       help='permitted CIDR for station certificates, repeat for additional ranges')
    serve.add_argument('--station-ca-dns-suffix', action='append', default=os.getenv('DECKLAB_STATION_CA_DNS_SUFFIXES', '').split(),
                       help='permitted DNS suffix for station certificates, repeat for additional suffixes')
    args = parser.parse_args()
    store = FleetStore(args.db)
    try:
        if args.command == 'project-token':
            print(store.project_token(args.project))
        elif args.command == 'invite':
            print(store.invite(args.project, args.pool))
        elif args.command == 'nodes':
            print(json.dumps(store.project_nodes(args.project), ensure_ascii=False))
        elif args.command == 'list-tokens':
            print('\n'.join(store.token_ids(args.project)))
        elif args.command == 'revoke-token':
            store.revoke_token(args.project, args.token_id)
        elif args.command == 'revoke-node':
            store.revoke_node(args.node_id)
        elif args.command == 'station-certificate-addresses':
            print(json.dumps(store.assign_certificate_names(args.node_id, args.address)))
        elif args.command == 'resolve-allocation':
            store.resolve_retired(args.allocation_id, args.reason, args.stopped)
        else:
            if bool(args.cert) != bool(args.key):
                parser.error('--cert and --key are used together')
            if not args.cert and args.bind != 'localhost' and not ipaddress.ip_address(args.bind).is_loopback:
                parser.error('public listeners require TLS; bind to loopback behind a reverse proxy')
            if args.cert and not args.public_origin:
                parser.error('set --public-origin for the service hostname')
            if bool(args.station_ca_chain) != bool(args.station_ca_key) or args.station_ca_key and not args.cert:
                parser.error('station issuance requires both CA files and a native HTTPS listener')
            issuer = None
            if args.station_ca_key:
                from .certificates import StationIssuer
                issuer = StationIssuer(args.station_ca_chain, args.station_ca_key,
                                       args.station_ca_ip_range, args.station_ca_dns_suffix)
            with FleetHTTP((args.bind, args.port), store, args.public_origin, bool(args.cert), issuer) as server:
                if args.cert:
                    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
                    context.load_cert_chain(args.cert, args.key)
                    server.socket = context.wrap_socket(server.socket, server_side=True)
                host = f'[{args.bind}]' if ':' in args.bind else args.bind
                display = args.public_origin or f'http://{host}:{server.server_address[1]}'
                print(f'DeckLab center listening at {display}', flush=True)
                try:
                    server.serve_forever()
                except KeyboardInterrupt:
                    pass
    except (ValueError, FleetError, OSError, ImportError) as error:
        parser.error(str(error))


if __name__ == '__main__':
    main()
