"""Task history and actions through the Web edge and a simulated collector."""
import json
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from decklab_core import web
from test_connection_access import api_request, protected_connection


def history(fixture):
    """Interleave ordinary downloads, a legacy receipt and a live batch."""
    store = fixture.manager.tasks.store
    ids = []
    with store.store.lock, store.store.db as db:
        db.execute("INSERT INTO boards VALUES(?,?,?,?,?,?,?)", ("EXAMPLE", "Example", "{}", 0, 0, "", ""))
    for index, (state, result, detail) in enumerate((
            ('completed', {'serial': 'EXAMPLE'}, {}),
            ('interrupted', {'operation': 'identify-batch', 'slots': [{'serial': 'EXAMPLE'}], 'cleanup_confirmed': False}, {}),
            ('completed', {}, {'slot_control': {'slot_number': 0}}),
            ('running', {}, {'identify_batch': {'controller': 'example'}}),
            ('running', {'operation': 'identify-batch', 'slots': []}, {'identify_batch': {}}))):
        task = store.create('hardware-enter-download', 'web', '', [{'serial': '', 'connection_id': 'example'}],
                            'example-request-%d' % index, '0' * 64)
        with store.store.lock, store.store.db as db:
            db.execute('UPDATE tasks SET state=?,result=?,created=? WHERE id=?', (state, json.dumps(result), index, task))
            db.execute('INSERT INTO flash_details VALUES(?,?,0)', (task, json.dumps(detail)))
            db.execute('INSERT INTO task_board_targets VALUES(?,?)', (task, 'EXAMPLE'))
        ids.append(task)
    return ids


def browser(url, token, route, body=None):
    request = Request(url + route, data=None if body is None else json.dumps(body).encode(), headers={
        'Cookie': 'decklab_share=' + token, 'Content-Type': 'application/json', 'Origin': url,
        'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'web'})
    try:
        with urlopen(request, timeout=5) as result:
            return result.status, json.load(result)
    except HTTPError as result:
        with result:
            return result.code, json.load(result)


class BatchVisibilityTests(unittest.TestCase):
    def test_batch_inspections_stay_private_without_hiding_single_board_inspections(self):
        with protected_connection() as fixture:
            store = fixture.manager.tasks.store
            ids = history(fixture)
            rows = []
            for index, (parent, suffix) in enumerate(((ids[2], ''), (ids[4], '-slot0'), (ids[4], '-slot3'))):
                request_id = 'identify-usb-' + parent + suffix
                task = store.create('flash-inspect', 'web', '', [{'serial': '', 'connection_id': 'example'}],
                                    request_id, '0' * 64)
                with store.store.lock, store.store.db as db:
                    db.execute('UPDATE tasks SET created=?,state=? WHERE id=?',
                               (10 + index, 'running' if index == 2 else 'completed', task))
                    detail = {'operation': 'eeprom-read', 'parent_task_id': parent}
                    db.execute('INSERT INTO flash_details VALUES(?,?,0)', (task, json.dumps(detail)))
                rows.append((task, request_id))
            member = fixture.grant_store.invite_collaborator('Reviewer', 'maintainer', False, 3600)[0]
            path = '/api/tasks?category=flashing&limit=1'
            owner = api_request(fixture.url, path, fixture.owner_token)[1]['tasks']
            self.assertEqual([t['id'] for t in owner], [rows[2][0]])
            for route, expected in ((path, [rows[0][0]]), (path + '&offset=1', []),
                                    ('/api/tasks', [rows[0][0], ids[2], ids[0]])):
                with self.subTest(route=route):
                    status, page = browser(fixture.url, member, route)
                    self.assertEqual(status, 200)
                    self.assertNotIn(ids[4], json.dumps(page))
                    self.assertEqual([t['id'] for t in page['tasks']], expected)
            for task, request_id in rows:
                for query in ('id=' + task, 'request_id=' + request_id):
                    with self.subTest(query=query):
                        route = '/api/task?' + query
                        self.assertEqual(api_request(fixture.url, route, fixture.owner_token)[0], 200)
                        self.assertEqual(browser(fixture.url, member, route)[0], 200 if task == rows[0][0] else 404)
                with self.subTest(events=task):
                    route = '/api/flash-events?id=' + task
                    self.assertEqual(api_request(fixture.url, route, fixture.owner_token)[0], 200)
                    self.assertEqual(browser(fixture.url, member, route)[0], 200 if task == rows[0][0] else 404)
            with self.subTest(action='flash recovery'):
                result = browser(fixture.url, member, '/api/flash-recovery',
                                 {'id': rows[1][0], 'attempt_id': '1' * 24})
                self.assertEqual(result[0], 404)
            self.assertEqual(browser(fixture.url, member, '/api/task-cancel', {'id': rows[2][0]})[0], 404)
            self.assertFalse(store.get(rows[2][0])['cancel_requested'])

            # Scope 1 filtered the parent but still returned the per-slot reads.
            send = web.Handler.send_header

            def first_scope(handler, name, value):
                send(handler, name, '1' if name == 'X-DeckLab-Task-Scope' else value)

            with mock.patch.object(web.Handler, 'send_header', first_scope), \
                    mock.patch.object(web.Handler, '_batch_owner', return_value=True):
                status, page = browser(fixture.url, member, path)
                self.assertEqual(status, 200)
                self.assertEqual([t['id'] for t in page['tasks']], [rows[0][0]])
                for task, _ in rows:
                    for prefix in ('/api/flash-events?id=', '/api/task?id='):
                        with self.subTest(legacy=prefix, task=task):
                            self.assertEqual(browser(fixture.url, member, prefix + task)[0],
                                             200 if task == rows[0][0] else 404)

    def test_shared_history(self):
        with protected_connection() as fixture:
            ids = history(fixture)
            owner = fixture.owner_token
            share = api_request(fixture.url, '/api/share-link', owner, {})[1]['path'].split('/')[-1]
            self.assertEqual([t['id'] for t in api_request(fixture.url, '/api/tasks', owner)[1]['tasks']], ids[::-1])
            tokens = [share] + [fixture.grant_store.invite_collaborator(role, role, False, 3600)[0]
                                for role in ('observer', 'operator', 'maintainer')]
            for index, token in enumerate(tokens):
                def get(path):
                    return browser(fixture.url, token, path)
                for suffix, expected in (('', [ids[2], ids[0]]), ('?limit=1', [ids[2]]),
                                         ('?limit=1&offset=1&target_serial=EXAMPLE', [ids[0]]),
                                         ('?offset=2', []), ('?category=flashing', [])):
                    with self.subTest(reader=index, suffix=suffix):
                        status, page = get('/api/tasks' + suffix)
                        self.assertEqual(status, 200)
                        self.assertEqual([t['id'] for t in page['tasks']], expected)
                for i in (1, 3, 4):
                    for query in ('id=' + ids[i], 'request_id=example-request-%d&lookup_actor=web' % i):
                        with self.subTest(reader=index, query=query):
                            self.assertEqual(get('/api/task?' + query)[0], 404)
                self.assertEqual(get('/api/task?request_id=example-request-2')[1]['task']['id'], ids[2])
            for token in (fixture.token, fixture.grant_store.issue('all')[0],
                          fixture.grant_store.issue('device', 'EXAMPLE')[0]):
                self.assertEqual(api_request(fixture.url, '/api/tasks', token)[1]['tasks'], [])
            self.assertEqual(api_request(fixture.url, '/api/task?request_id=example-request-1', owner)[1]['task']['id'],
                             ids[1])

    def test_maintainer_review_and_task_window_do_not_reveal_a_batch(self):
        with protected_connection() as fixture, mock.patch.object(web.ArchiveQueries, 'serial_interval',
                                                                  return_value={'data': 'example'}):
            ids = history(fixture)
            fixture.device.record = fixture.manager.store.get('EXAMPLE')
            fixture.manager.boards['EXAMPLE'] = fixture.device.board
            agent = fixture.grant_store.issue('all', role='maintainer')[0]
            self.assertEqual(api_request(fixture.url, '/api/task?id=' + ids[1], agent)[0], 404)
            member = fixture.grant_store.invite_collaborator('Operator', 'maintainer', False, 3600)[0]
            prefix = '/api/logs?key=Example&task_window='
            self.assertEqual(browser(fixture.url, member, prefix + ids[1])[0], 404)
            self.assertEqual(browser(fixture.url, member, prefix + ids[2])[0], 200)
            self.assertEqual(api_request(fixture.url, prefix + ids[1], fixture.owner_token)[0], 200)
            url = 'http://%s:%d' % fixture.control.RequestHandlerClass.collector_socket[:2]
            self.assertEqual(api_request(url, prefix + ids[1], '')[0], 404)

    def test_collector_requires_both_headers_and_no_grant(self):
        with protected_connection() as fixture:
            task = history(fixture)[-1]
            url = 'http://%s:%d' % fixture.control.RequestHandlerClass.collector_socket[:2]
            owner = {'X-DeckLab-Actor': 'web', 'X-DeckLab-Owner': '1'}
            for headers in ({}, {'X-DeckLab-Actor': 'web'}, {'X-DeckLab-Owner': '1'},
                            dict(owner, **{'X-DeckLab-Grant-Generation': '1'}),
                            dict(owner, **{'X-DeckLab-Collaborator': '{}'}),
                            dict(owner, **{'X-DeckLab-Connection': 'example'})):
                with self.subTest(headers=headers):
                    self.assertEqual(api_request(url, '/api/task?id=' + task, '', headers=headers)[0], 404)
                    for route in ('/api/task-cancel', '/api/task-recovery'):
                        self.assertEqual(api_request(url, route, '', {'id': task, 'actor': 'web'}, headers=headers)[0],
                                         404)
            self.assertFalse(fixture.manager.tasks.store.get(task)['cancel_requested'])

    def test_web_only_upgrade_filters_the_legacy_collector(self):
        send = web.Handler.send_header

        def legacy(handler, name, value):
            if name != 'X-DeckLab-Task-Scope':
                send(handler, name, value)

        with protected_connection() as fixture, mock.patch.object(web.Handler, 'send_header', legacy), \
                mock.patch.object(web.Handler, '_batch_owner', return_value=True):
            ids = history(fixture)
            member = fixture.grant_store.invite_collaborator('Operator', 'operator', False, 3600)[0]
            for offset, want in enumerate((ids[2], ids[0])):
                status, result = browser(fixture.url, member, '/api/tasks?target_serial=EXAMPLE&limit=1&offset=%d' % offset)
                self.assertEqual(status, 200)
                self.assertEqual([row['id'] for row in result['tasks']], [want])
            for path in ('/api/task?id=' + ids[3], '/api/task?request_id=example-request-1'):
                self.assertEqual(browser(fixture.url, member, path)[0], 404)
            self.assertEqual(browser(fixture.url, member, '/api/task-cancel', {'id': ids[4]})[0], 404)
            self.assertFalse(fixture.manager.tasks.store.get(ids[4])['cancel_requested'])

    def test_older_registry_keeps_its_query_protocol(self):
        with protected_connection() as fixture:
            ids = history(fixture)
            rows = [fixture.manager.tasks.store.get(task) for task in reversed(ids)]
            reader = mock.Mock(ready={'identify_batch': True})

            def query(**params):
                self.assertNotIn('hide_batches', params)
                if params['task_id']:
                    return {'task': rows[0]}
                start = params['offset']
                return {'tasks': rows[start:start + params['limit']]}

            reader.query.side_effect = query
            fixture.manager.task_receipt_reader = reader
            member = fixture.grant_store.invite_collaborator('Observer', 'observer', False, 3600)[0]
            _, page = browser(fixture.url, member, '/api/tasks?limit=1&offset=1')
            self.assertEqual([t['id'] for t in page['tasks']], [ids[0]])
            self.assertEqual(browser(fixture.url, member, '/api/task?id=' + ids[4])[0], 404)
            reader.ready['hide_batches'] = True
            _, page = browser(fixture.url, member, '/api/tasks?limit=1&offset=1')
            self.assertEqual([t['id'] for t in page['tasks']], [ids[0]])
            reader.ready['hide_batch_readers'] = True
            reader.query.reset_mock()
            reader.query.side_effect = None
            reader.query.return_value = {'tasks': [rows[4]]}
            browser(fixture.url, member, '/api/tasks?limit=1&offset=1')
            reader.query.assert_called_once()
            self.assertIs(reader.query.call_args.kwargs['hide_batches'], True)
            self.assertEqual(reader.query.call_args.kwargs['offset'], 1)

    def test_batch_cancel_and_recovery(self):
        with protected_connection() as fixture:
            ids = history(fixture)
            member = fixture.grant_store.invite_collaborator('Operator', 'maintainer', False, 3600)[0]
            with mock.patch.object(fixture.manager.tasks, 'force_terminate', return_value={'id': ids[4]}) as terminate:
                with self.subTest(action='recovery'):
                    self.assertEqual(browser(fixture.url, member, '/api/task-recovery',
                                             {'id': ids[4], 'force': True})[0], 404)
                    terminate.assert_not_called()
            with self.subTest(action='cancel'):
                self.assertEqual(browser(fixture.url, member, '/api/task-cancel', {'id': ids[4]})[0], 404)
                self.assertFalse(fixture.manager.tasks.store.get(ids[4])['cancel_requested'])
            self.assertEqual(browser(fixture.url, member, '/api/task-cancel', {'id': ids[2]})[0], 200)
            status, result = api_request(fixture.url, '/api/task-cancel', fixture.owner_token, {'id': ids[4]})
            self.assertEqual(status, 200)
            self.assertTrue(result['task']['cancel_requested'])
