"""Real local HTTP streams with isolated spools; no hardware or external network."""
from contextlib import closing, contextmanager
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import socket
import tempfile
import threading
import time
import unittest
from unittest import mock
from types import SimpleNamespace

from decklab_core.image_download import ImageDownloads, _addresses, fetch_image, image_url
from decklab_core.storage import Store
from decklab_core.tasks import TaskError, TaskManager
from decklab_core.transfer_artifacts import ArtifactPolicy, TransferArtifacts

DATA = b'opensbi-test-payload' * 100


class ImageHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        route = self.path.split('?')[0]
        if route in ('/redirect', '/loop'):
            self.send_response(302)
            self.send_header('Location', '/image' if route == '/redirect' else '/loop')
            self.end_headers()
            return
        self.send_response(403 if route == '/denied' else 200)
        if route != '/unknown':
            self.send_header('Content-Length', str(len(DATA) + (5 if route == '/truncated' else 0)))
        self.end_headers()
        self.wfile.write(DATA)


@contextmanager
def fixture():
    with tempfile.TemporaryDirectory() as directory, ThreadingHTTPServer(('127.0.0.1', 0), ImageHandler) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        with closing(Store(directory + '/registry.sqlite3')) as store:
            artifacts = TransferArtifacts(store, directory + '/images', ArtifactPolicy(
                max_file=8192, max_total=32768, reserve_free=0))
            # Download transport tests do not launch a machine-installed flasher.
            # Automatic native preparation is covered by test_image_preparation.
            manager = SimpleNamespace(store=store, artifacts=artifacts, tasks=TaskManager(store),
                                      flash_executor=SimpleNamespace(supports_image_preparation=False))
            address = server.server_address
            with mock.patch('decklab_core.image_download._addresses', return_value=[
                    (socket.AF_INET, socket.SOCK_STREAM, socket.IPPROTO_TCP, address)]):
                try:
                    yield manager, 'http://127.0.0.1:%d' % address[1]
                finally:
                    manager.tasks.close()
        server.shutdown()
        thread.join(3)


def wait_task(manager, task):
    for _ in range(200):
        current = manager.tasks.store.get(task['id'])
        if current['state'] not in ('queued', 'running'):
            return current
        time.sleep(.01)
    raise AssertionError('download task did not finish')


class ImageDownloadTests(unittest.TestCase):
    def start(self, manager, url, request='download-test-01', **values):
        payload = dict(url=url, request_id=request, name='opensbi.itb', **values)
        result = ImageDownloads(manager).start(payload, SimpleNamespace(serial=''))
        self.assertEqual(result.status, 202, result.payload)
        return wait_task(manager, result.payload['task'])

    def test_redirect_download_hash_and_idempotent_request_publish_reusable_payload(self):
        with fixture() as (manager, url):
            task = self.start(manager, url + '/redirect?secret=do-not-record', sha256=hashlib.sha256(DATA).hexdigest())
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['outcome'], 'verified')
            self.assertEqual(task['result']['download'], {'name': 'opensbi.itb', 'transport': 'http',
                                                          'redirects': 1, 'http_status': 200, 'checksum': 'matched',
                                                          'declared_bytes': len(DATA), 'cache_reservation_bytes': len(DATA)})
            stages = [step['phase'] for step in task['progress']['stages']]
            self.assertIn('following-image-redirect', stages)
            self.assertEqual(stages[-3:], ['image-download', 'sealing-image-cache', 'image-ready'])
            self.assertNotIn('do-not-record', json.dumps(task))
            row = task['result']['artifact']
            self.assertEqual(row['size'], len(DATA))
            self.assertEqual(row['sha256'], hashlib.sha256(DATA).hexdigest())
            with manager.artifacts.open(row['id']) as stream:
                self.assertEqual(stream.read(), DATA)
            again = self.start(manager, url + '/redirect?secret=do-not-record', sha256=row['sha256'])
            self.assertEqual(again['id'], task['id'])
            changed = ImageDownloads(manager).start({'url': url + '/other', 'request_id': 'download-test-01'},
                                                    SimpleNamespace(serial=''))
            self.assertEqual(changed.status, 409)
            self.assertNotIn('secret', str(task))
            manager.artifacts.claim(row['id'], task['id'])

    def test_unknown_length_reservation_shrinks_to_actual_size(self):
        with fixture() as (manager, url):
            task = self.start(manager, url + '/unknown')
            self.assertEqual(task['state'], 'completed', task)
            row = manager.artifacts.get(task['result']['artifact']['id'])
            self.assertEqual((row['size'], row['received'], row['task_id']), (len(DATA), len(DATA), None))

    def test_catalog_and_new_request_reuse_exact_cached_url_until_deleted(self):
        from decklab_core.image_catalog import mark_downloads
        with fixture() as (manager, url):
            url += '/opensbi.itb'
            response = ImageDownloads(manager).start({'url': url, 'request_id': 'legacy-plain-url'})
            original = wait_task(manager, response.payload['task'])
            artifact = original['result']['artifact']
            same, other = {'url': url, 'name': artifact['name']}, {'url': url + '?other', 'name': artifact['name']}
            mark_downloads(manager, {'entries': [same, other]})
            self.assertEqual(same['download_state'], 'cached')
            self.assertNotIn('download_state', other)
            with mock.patch('decklab_core.image_download.fetch_image', side_effect=AssertionError('cache fetched again')):
                reused = self.start(manager, url, 'use-another-request')
            self.assertEqual(reused['id'], original['id'])
            self.assertEqual(reused['result']['artifact']['id'], artifact['id'])
            manager.artifacts.remove(artifact['id'])
            same.pop('download_state')
            mark_downloads(manager, {'entries': [same]})
            self.assertNotIn('download_state', same)
            self.assertEqual(self.start(manager, url, 'use-another-request')['id'], original['id'])
            self.assertNotEqual(self.start(manager, url, 'new-after-deletion')['id'], original['id'])

    def test_catalog_download_state_uses_original_actor_and_board(self):
        from decklab_core.image_catalog import mark_downloads

        with fixture() as (manager, url):
            url += '/opensbi.itb'
            actor = 'shared-agent/example'
            board = SimpleNamespace(serial='SN-EXAMPLE')
            release = threading.Event()
            waiting = threading.Event()

            def gated_fetch(*args, **kwargs):
                waiting.set()
                if not release.wait(5):
                    raise AssertionError('download was not released')
                return fetch_image(*args, **kwargs)

            def state(requester, serial):
                entry = {'url': url, 'name': 'opensbi.itb'}
                mark_downloads(manager, {'entries': [entry]}, requester, serial)
                return entry.get('download_state')

            with mock.patch('decklab_core.image_download.fetch_image', side_effect=gated_fetch):
                try:
                    submission = ImageDownloads(manager).start(
                        {'url': url, 'request_id': 'agent-catalog-download'}, board, actor=actor)
                    self.assertEqual(submission.status, 202, submission.payload)
                    self.assertTrue(waiting.wait(2))
                    self.assertEqual(state(actor, board.serial), 'downloading')
                    self.assertIsNone(state(actor, 'SN-OTHER'))
                    self.assertIsNone(state('shared-agent/other', board.serial))
                    self.assertIsNone(state('web', board.serial))
                finally:
                    release.set()
                self.assertEqual(wait_task(manager, submission.payload['task'])['state'], 'completed')
            self.assertEqual(state(actor, board.serial), 'cached')

    def test_second_request_attaches_to_active_download(self):
        with fixture() as (manager, url):
            release = threading.Event()
            def delayed(*args, **kwargs):
                if not release.wait(3):
                    raise AssertionError('download was not released')
                return fetch_image(*args, **kwargs)
            def start(request):
                return ImageDownloads(manager).start({'url': url, 'request_id': request}).payload
            with mock.patch('decklab_core.image_download.fetch_image', side_effect=delayed) as fetch:
                try:
                    first, second = start('parallel-download-a'), start('parallel-download-b')
                    self.assertEqual(first['task']['id'], second['task']['id'])
                finally:
                    release.set()
                self.assertEqual(wait_task(manager, first['task'])['state'], 'completed')
                self.assertEqual(fetch.call_count, 1)

    def test_bad_checksum_truncated_denied_and_redirect_loop_never_publish(self):
        for path, checksum, phase in (('/image', '0' * 64, 'sealing-image-cache'),
                                      ('/truncated', None, 'image-download'),
                                      ('/denied?token=private', None, 'waiting-image-response'),
                                      ('/loop', None, 'following-image-redirect')):
            with self.subTest(path=path), fixture() as (manager, url):
                task = self.start(manager, url + path, sha256=checksum)
                self.assertEqual(task['state'], 'failed', task)
                self.assertEqual(task['progress']['phase'], phase)
                self.assertEqual(task['progress']['stages'][-1]['phase'], phase)
                self.assertNotIn('private', json.dumps(task))
                from decklab_core.image_catalog import library
                self.assertEqual([row['id'] for row in library(manager, history=True)['tasks']], [task['id']])
                self.assertEqual(library(manager, 'other-actor', history=True)['tasks'], [])
                self.assertEqual(manager.store.db.execute("SELECT COUNT(*) FROM transfer_artifacts WHERE state='ready'").fetchone()[0], 0)
                self.assertEqual(list(manager.artifacts.root.glob('*.part')), [])

    def test_oversized_image_rejected_before_reserving_artifact(self):
        with fixture() as (manager, url):
            manager.artifacts.policy = ArtifactPolicy(max_file=32, max_total=64, reserve_free=0)
            task = self.start(manager, url + '/image')
            self.assertEqual(task['state'], 'failed')
            self.assertIn('size limit', task['error'])

    def test_cancel_discards_partial_file_and_restart_never_replays_download(self):
        with fixture() as (manager, url):
            from decklab_core.tasks import TaskContext
            task_id = manager.tasks.store.create('image-download', 'web', '', [{'serial': '', 'connection_id': 'images'}])
            context = TaskContext(task_id, manager.tasks.store)
            original = manager.artifacts.append
            def cancel_after_chunk(*args, **kwargs):
                result = original(*args, **kwargs)
                context.cancel()
                return result
            with mock.patch.object(manager.artifacts, 'append', side_effect=cancel_after_chunk):
                from decklab_core.tasks import TaskCancelled
                with self.assertRaises(TaskCancelled):
                    fetch_image(manager.artifacts, context, url + '/image', '', 'opensbi.itb')
            self.assertEqual(list(manager.artifacts.root.glob('*.part')), [])
            manager.tasks.store.recover()
            manager.artifacts.recover()
            self.assertEqual(manager.tasks.store.get(task_id)['state'], 'interrupted')

    def test_import_requires_request_id_for_both_agents_and_humans(self):
        with fixture() as (manager, url):
            actions = ImageDownloads(manager)
            self.assertEqual(actions.start({'url': url}, SimpleNamespace(serial=''), 'agent').status, 400)
            self.assertEqual(actions.start({'url': url}, SimpleNamespace(serial='')).status, 400)

    def test_url_and_dns_policy_allows_lan_repositories_without_host_local_access(self):
        for url in ('file:///etc/passwd', 'http://user:pass@example.com/x', 'http://a/#x', 'https://a:99999/x', 'http://a/\nX'):
            with self.subTest(url=url), self.assertRaises(TaskError):
                image_url(url)
        for address in ('127.0.0.1', '169.254.169.254', '0.0.0.0', '::1', '::ffff:127.0.0.1'):
            with self.subTest(address=address), mock.patch('socket.getaddrinfo', return_value=[
                    (socket.AF_INET, socket.SOCK_STREAM, 6, '', (address, 80))]), self.assertRaises(TaskError):
                _addresses('example.test', 80)
        with mock.patch('socket.getaddrinfo', return_value=[
                (socket.AF_INET, socket.SOCK_STREAM, 6, '', ('10.23.45.10', 80))]):
            self.assertEqual(_addresses('repo.lan', 80)[0][3][0], '10.23.45.10')

    def test_windows_tls_uses_native_store_without_global_ssl_injection(self):
        import ssl
        from decklab_core.image_download import image_ssl_context
        native=mock.Mock()
        with mock.patch('decklab_core.image_download.sys.platform','win32'), \
                mock.patch.dict('sys.modules',{'truststore':SimpleNamespace(SSLContext=native)}), \
                mock.patch('decklab_core.image_download.ssl.create_default_context') as default:
            self.assertIs(image_ssl_context(),native.return_value)
            native.assert_called_once_with(ssl.PROTOCOL_TLS_CLIENT)
            default.assert_not_called()
        with mock.patch('decklab_core.image_download.sys.platform','linux'), \
                mock.patch('decklab_core.image_download.ssl.create_default_context') as default:
            self.assertIs(image_ssl_context(),default.return_value)
