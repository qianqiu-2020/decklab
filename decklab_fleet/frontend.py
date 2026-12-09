"""Serve the resource center dashboard and its static assets."""
from importlib.resources import files

PACKAGE = files('decklab_fleet')
UI = PACKAGE.joinpath('ui')
if not UI.joinpath('index.html').is_file():
    UI = PACKAGE.parent.joinpath('native', 'fleet-center', 'ui')
PREACT = PACKAGE.parent.joinpath('vendor', 'preact')
ASSETS = {'/': (UI.joinpath('index.html'), 'text/html; charset=utf-8'),
          '/ui/app.js': (UI.joinpath('app.js'), 'text/javascript; charset=utf-8'),
          '/ui/style.css': (UI.joinpath('style.css'), 'text/css; charset=utf-8'),
          '/ui/preact.umd.js': (PREACT.joinpath('preact.umd.js'), 'text/javascript; charset=utf-8'),
          '/ui/preact-license.txt': (PREACT.joinpath('LICENSE'), 'text/plain; charset=utf-8')}


def handle_frontend(handler, method, path):
    if path not in ASSETS:
        return handler.send_error(404)
    if method not in ('GET', 'HEAD'):
        return handler.empty_response(405, 'GET, HEAD')
    resource, media_type = ASSETS[path]
    content = resource.read_bytes()
    handler.send_response(200)
    handler.send_header('Content-Type', media_type)
    handler.send_header('Content-Length', str(len(content)))
    handler.send_header('Cache-Control', 'no-store')
    handler.send_header('Referrer-Policy', 'no-referrer')
    handler.send_header('X-Content-Type-Options', 'nosniff')
    handler.send_header('Content-Security-Policy', "default-src 'none'; script-src 'self'; style-src 'self'; "
                        "connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
    handler.end_headers()
    if method == 'GET':
        handler.wfile.write(content)
