"""Loopback Home Assistant registry and REST fixture for control tests."""
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import threading

from decklab_core.websocket_io import _protocol_modules


TOKEN = 'fixture-token'
CONTROLLER = 'controllerA'
SLOT = CONTROLLER + '/0'
SIBLING_SLOT = CONTROLLER + '/1'
RESET = 'switch.controllera_board_0_reset'
DOWNLOAD = 'button.controllera_board_0_fastboot_mode'
SIBLING_RESET = 'button.controllera_board_1_reset'
SIBLING_DOWNLOAD = 'switch.controllera_board_1_fastboot_mode'
ENTITIES = (RESET, DOWNLOAD, SIBLING_RESET, SIBLING_DOWNLOAD)
REGISTRY_COMMANDS = (
    ('config/area_registry/list', 'areas'),
    ('config/device_registry/list', 'devices'),
    ('config/entity_registry/list', 'entities'),
)
SET_NUMBER = '/api/services/number/set_value'
SERVICES = ('/api/services/switch/turn_on', '/api/services/button/press', SET_NUMBER)


@contextmanager
def ha_fixture():
    """Yield the loopback origin and mutable responses and request logs."""
    state = {
        'requests': [], 'websocket_messages': [],
        'areas': [{'area_id': 'fixture-area', 'name': 'Fixture area'}],
        'devices': [{'id': CONTROLLER, 'name': 'Fixture controller', 'area_id': 'fixture-area'}],
        'entities': [{'entity_id': entity, 'device_id': CONTROLLER, 'platform': 'esphome'}
                     for entity in ENTITIES],
        'states': {entity: {'entity_id': entity, 'state': 'unknown'} for entity in ENTITIES},
        'get_status': 200, 'post_status': 200, 'post_body': [],
        'post_redirect': '', 'drop_ack': False, 'after_post': None,
        'read_tokens': {TOKEN}, 'control_tokens': {}, 'update_numbers': True,
    }
    module, events = _protocol_modules()

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def reply(self, status, body=None, *, location=''):
            raw = b''
            if isinstance(body, bytes):
                raw = body
            elif body is not None:
                raw = json.dumps(body).encode('utf-8')
            self.send_response(status)
            self.send_header('Content-Length', str(len(raw)))
            if location:
                self.send_header('Location', location)
            self.end_headers()
            if raw:
                self.wfile.write(raw)

        def authorized(self, body):
            auth = self.headers.get('Authorization')
            state['requests'].append((self.command, self.path, body, auth))
            if auth not in {'Bearer ' + token for token in state['read_tokens']}:
                self.reply(401)
                return False
            return True

        def do_GET(self):
            if self.path == '/api/websocket':
                self.websocket()
                return
            if not self.authorized(None):
                return
            prefix = '/api/states/'
            entity = self.path[len(prefix):]
            if not self.path.startswith(prefix) or entity not in state['states']:
                self.reply(404)
                return
            self.reply(state['get_status'], state['states'][entity])

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            if not self.authorized(body):
                return
            if self.path not in SERVICES:
                self.reply(404)
                return
            controller_token = state['control_tokens'].get(body.get('entity_id'))
            if controller_token and self.headers.get('Authorization') != 'Bearer ' + controller_token:
                self.reply(403)
                return
            if state['after_post'] is not None:
                state['after_post']()
            if state['drop_ack']:
                self.close_connection = True
                return
            if state['post_redirect']:
                status = state['post_status'] if state['post_status'] != 200 else 307
                self.reply(status, location=state['post_redirect'])
                return
            if self.path == SET_NUMBER and state['post_status'] == 200 and state['update_numbers']:
                state['states'][body['entity_id']]['state'] = str(float(body['value']))
            self.reply(state['post_status'], state['post_body'])

        def websocket(self):
            self.close_connection = True
            self.connection.settimeout(5)
            peer = module.WSConnection(module.ConnectionType.SERVER)
            peer.initiate_upgrade_connection(
                [(name.encode('ascii'), value.encode('latin-1')) for name, value in self.headers.raw_items()],
                self.path,
            )
            if not any(isinstance(event, events.Request) for event in peer.events()):
                self.reply(400)
                return
            self.connection.sendall(peer.send(events.AcceptConnection()))

            def send(message):
                self.connection.sendall(peer.send(events.TextMessage(data=json.dumps(message))))

            messages = self.websocket_messages(peer)
            send({'type': 'auth_required'})
            auth = next(messages, None)
            if (not isinstance(auth, dict) or auth.get('type') != 'auth'
                    or auth.get('access_token') not in state['read_tokens']):
                if auth is not None:
                    send({'type': 'auth_invalid'})
                return
            send({'type': 'auth_ok'})
            for index, (command, key) in enumerate(REGISTRY_COMMANDS, start=1):
                message = next(messages, None)
                if message is None:
                    return
                accepted = message == {'id': index, 'type': command}
                send({'type': 'result', 'id': index, 'success': accepted,
                      'result': state[key] if accepted else []})
                if not accepted:
                    return

        def websocket_messages(self, peer):
            fragments = []
            while data := self.rfile.read1(65536):
                peer.receive_data(data)
                for event in peer.events():
                    if isinstance(event, events.CloseConnection):
                        return
                    if not isinstance(event, events.TextMessage):
                        continue
                    fragments.append(event.data)
                    if event.message_finished:
                        message = json.loads(''.join(fragments))
                        fragments.clear()
                        state['websocket_messages'].append(message)
                        yield message

    with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as server:
        listener = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': .05}, daemon=True)
        listener.start()
        try:
            yield 'http://127.0.0.1:' + str(server.server_port), state
        finally:
            server.shutdown()
            listener.join()
