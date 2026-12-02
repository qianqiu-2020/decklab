"""Serve one verified board archive over authenticated read-only HTTPS for an installation fixture."""
import argparse
import hmac
from http import HTTPStatus
from http.client import HTTPException
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import re
import sys
from urllib.parse import urlencode

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from decklab_core.backend_link import server_context, validate_token
from tools.benchmark_linux_install import PinnedArchive, UnixHTTPConnection


def archive_handler(source, token):
    credential = ('Bearer ' + validate_token(token)).encode()

    class ArchiveHandler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_GET(self):
            if not hmac.compare_digest(self.headers.get('Authorization', '').encode(), credential):
                self.send_error(HTTPStatus.UNAUTHORIZED)
                return
            if self.headers.get('X-DeckLab-Connection', source.connection) != source.connection:
                self.send_error(HTTPStatus.CONFLICT)
                return
            try:
                if self.path == '/benchmark/identity':
                    # A client accepts this bridge only after the actual current board
                    # and original output bytes match the configured session.
                    status, _ = source.response('/api/log?' + urlencode(source.query))
                    data = dict(schema='decklab-readonly-archive-v1', **source.identity) if status == 200 else {}
                else:
                    status, data = source.response(self.path)
            except (OSError, HTTPException, KeyError, ValueError, TypeError):
                status, data = 502, {}
            raw = json.dumps(data).encode()
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Cache-Control', 'no-store')
            self.send_header('Content-Length', str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

    return ArchiveHandler


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument('--socket', required=True, type=Path)
    cli.add_argument('--bind', default='127.0.0.1')
    cli.add_argument('--port', type=int, required=True)
    cli.add_argument('--cert', type=Path, required=True)
    cli.add_argument('--key-file', type=Path, required=True, help='TLS server private key')
    cli.add_argument('--token-file', type=Path, required=True)
    cli.add_argument('--key', required=True, help='board key')
    cli.add_argument('--serial', required=True)
    cli.add_argument('--archive', required=True)
    cli.add_argument('--offset', type=int, required=True)
    cli.add_argument('--line-sha256', required=True)
    cli.add_argument('--allow-preview', action='store_true',
                     help='serve the same single line in the browser archive preview format')
    args = cli.parse_args()
    if (not 1 <= args.port <= 65535 or args.offset < 0 or not re.fullmatch('[a-f0-9]{64}', args.line_sha256)
            or args.archive in ('', '.', '..') or Path(args.archive).name != args.archive):
        cli.error('expected a valid port, archive filename, nonnegative offset and SHA-256')
    try:
        context = server_context(str(args.cert), str(args.key_file))
        source = PinnedArchive(lambda: UnixHTTPConnection(str(args.socket), timeout=8), args.key, args.serial,
                               args.archive, args.offset, args.line_sha256, browser=args.allow_preview)
        handler = archive_handler(source, args.token_file.read_text().strip())
        with ThreadingHTTPServer((args.bind, args.port), handler) as srv:
            srv.socket = context.wrap_socket(srv.socket, server_side=True)
            print('Read-only archive fixture ready; stop it with Ctrl+C.', flush=True)
            srv.serve_forever()
    except KeyboardInterrupt:
        pass
    except (OSError, ValueError, RuntimeError, KeyError) as exc:
        cli.exit(1, str(exc) + '\n')


if __name__ == '__main__':
    main()
