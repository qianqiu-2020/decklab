import concurrent.futures
import http.client
import json
import queue
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from unittest.mock import patch

from decklab_fleet.http import FleetHTTP
from decklab_fleet.store import FleetError, FleetStore
from tools.build_fleet_center import build


class FleetCenterTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'center.sqlite'
        self.now = 1000
        self.store = FleetStore(self.path, lambda: self.now)
        self.project = self.store.project_token('devices')
        self.other = self.store.project_token('other-team')

    def node(self, name, pool='personal', project='devices'):
        invitation = self.store.invite(project, pool)
        credential = ('station-credential-' + name).ljust(40, 'x')
        args = {'token': credential, 'name': name}
        registered = self.store.enroll(invitation, args)
        self.assertEqual(self.store.enroll(invitation, args), registered)
        with self.assertRaisesRegex(FleetError, 'invitation-used'):
            self.store.enroll(invitation, {**args, 'token': 'different-test-credential'.ljust(40, 'x')})
        return credential, registered['node_id']

    def sync(self, credential, serial, available=True, receipts=(), paused=False):
        inventory = [] if not serial else [{'id': serial, 'serial': serial, 'model': 'Pico',
            'available': available, 'capabilities': ['serial', 'board-test'], 'connection_id': 'uart-2'}]
        return self.store.sync(credential, {'resources': inventory, 'receipts': list(receipts), 'paused': paused})['commands']

    def allocate(self, request='ci-pipeline-123'):
        return self.store.allocate(self.project, {'request_id': request, 'capabilities': ['serial'], 'ttl': 60})['allocation']

    def command(self, aid, request, kind, args):
        return self.store.command(self.project, aid, {'request_id': request, 'kind': kind, 'args': args})['command']

    def receipt(self, cmd, status='ok', result=None):
        return {'command_id': cmd['command_id'], 'status': status, 'result': result or {}}

    def test_idle_heartbeats_do_not_enumerate_the_project(self):
        station, _ = self.node('idle-rack', 'rack')
        with patch.object(self.store, '_inventory', wraps=self.store._inventory) as inventory:
            self.assertEqual(self.sync(station, 'A'), [])
            self.assertEqual(self.sync(station, 'B'), [])
            inventory.assert_not_called()
            self.assertEqual(self.allocate()['serial'], 'B')
            inventory.assert_called_once()

    def test_rack_preferred_lease_and_operation_recovery(self):
        desk, _ = self.node('desk')
        rack, rid = self.node('rack', 'rack')
        self.sync(desk, 'A')
        self.sync(rack, 'B')
        lease = self.allocate()
        aid = lease['id']
        self.assertEqual((lease['node_id'], lease['state']), (rid, 'claiming'))
        self.assertEqual(self.allocate()['id'], aid)
        self.assertEqual(self.sync(desk, 'A'), [])
        claim, = self.sync(rack, 'B')
        self.assertEqual((claim['kind'], claim['serial']), ('claim','B'))
        self.store = FleetStore(self.path, lambda: self.now)
        self.assertEqual(self.sync(rack, 'B', available=False), [claim])
        self.sync(rack, 'B', available=False, receipts=[self.receipt(claim)])
        self.assertEqual(self.store.allocation(self.project, aid)['allocation']['state'], 'active')
        with self.assertRaisesRegex(FleetError, 'task-not-authorized'):
            self.command(aid, 'start-case-one', 'task-start', {'kind': 'board-test'})
        operation = self.command(aid, 'open-terminal-1', 'terminal-open', {'channel':'serial'})
        self.assertEqual(self.command(aid, 'open-terminal-1', 'terminal-open', {'channel':'serial'}), operation)
        with self.assertRaisesRegex(FleetError, 'request-conflict'):
            self.command(aid, 'open-terminal-1', 'release', {})
        forwarded, = self.sync(rack, 'B', False)
        self.assertEqual(forwarded['command_id'], operation['id'])
        self.sync(rack, 'B', False, [self.receipt(forwarded, result={'session_id':'test-console'})])
        self.assertEqual(self.store.result(self.project, aid, operation['id'])['command']['result']['session_id'], 'test-console')
        with self.assertRaisesRegex(FleetError, 'allocation-not-found'):
            self.store.result(self.other, aid, operation['id'])
        self.now += 100
        self.assertEqual(self.store.allocation(self.project, aid)['allocation']['state'], 'recovery')
        with self.assertRaisesRegex(FleetError, 'allocation-not-active'):
            self.command(aid, 'another-terminal', 'terminal-open', {'channel':'serial'})
        self.command(aid, 'release-it-now', 'release', {})
        release, = self.sync(rack, 'B', False)
        self.assertEqual(self.store.allocation(self.project, aid)['allocation']['state'], 'releasing')
        self.sync(rack, 'B', True, [self.receipt(release)])
        self.assertEqual(self.store.allocation(self.project, aid)['allocation']['state'], 'released')

    def test_duplicate_serial_or_stale_node_is_not_assignable(self):
        a, _ = self.node('node1')
        b, _ = self.node('node2')
        self.sync(a, 'dupe')
        self.sync(b, 'dupe')
        self.assertTrue(all(r['conflict'] for r in self.store.resources(self.project)['resources']))
        self.assertEqual(self.allocate()['state'], 'queued')
        self.sync(a, None)
        claim, = self.sync(b, 'dupe')
        self.assertEqual(claim['kind'], 'claim')
        self.sync(b, 'dupe', receipts=[self.receipt(claim, 'unknown')])
        self.now += 150
        self.sync(a, 'dupe')
        self.assertEqual(self.allocate('another-job-id')['state'], 'queued')

    def test_simultaneous_claim_and_cancel_unsent(self):
        station, _ = self.node('station')
        self.sync(station, 'A')
        with concurrent.futures.ThreadPoolExecutor(max_workers=8) as workers:
            leases = list(workers.map(lambda i: self.allocate(f'pipeline-{i}'), range(8)))
        winner, = [l for l in leases if l['state'] == 'claiming']
        self.assertEqual(len([l for l in leases if l['state'] == 'queued']), 7)
        release = self.command(winner['id'], 'cancel-before-send', 'release', {})
        self.assertEqual(release['status'], 'ok')
        self.assertEqual(self.store.allocation(self.project, winner['id'])['allocation']['state'], 'released')
        second, = self.sync(station, 'A')
        self.assertNotEqual(second['allocation_id'], winner['id'])
        self.assertEqual(second['kind'], 'claim')

    def test_project_isolation_and_node_pause(self):
        test, _ = self.node('station')
        self.sync(test, 'unit', paused=True)
        self.assertEqual(self.allocate()['state'], 'queued')
        self.assertEqual(self.store.resources(self.other)['resources'], [])
        with self.assertRaisesRegex(FleetError, 'invalid-token'):
            self.store.resources(test)
        claim, = self.sync(test, 'unit')
        self.sync(test, 'unit', receipts=[self.receipt(claim,'busy')])
        self.assertEqual(self.store.allocation(self.project, claim['allocation_id'])['allocation']['state'], 'queued')
        self.assertEqual(self.store.allocations(self.other)['allocations'], [])

    def test_unenroll_is_exact_idempotent_and_requires_settled_lease(self):
        station, node_id = self.node('temporary')
        peer, peer_id = self.node('other', project='other-team')
        self.sync(station, 'PICO')
        self.sync(peer, 'OTHER')
        allocation_id = self.allocate()['id']
        claim, = self.sync(station, 'PICO')
        self.sync(station, 'PICO', False, [self.receipt(claim)])
        for token, selected in ((self.project, node_id), (peer, node_id), (station, peer_id)):
            with self.assertRaisesRegex(FleetError, 'invalid-token'):
                self.store.unenroll(token, {'node_id':selected})
        with self.assertRaisesRegex(FleetError, 'node-has-unsettled-allocations'):
            self.store.unenroll(station, {'node_id':node_id})
        self.assertEqual(self.store.allocation(self.project, allocation_id)['allocation']['state'], 'active')
        operation = self.command(allocation_id, 'release-original', 'release', {})
        release, = self.sync(station, 'PICO', False)
        self.sync(station, 'PICO', True, [self.receipt(release, result={'released':True})])
        expected = {'node_id':node_id, 'retired':True}
        for _ in range(2):
            self.assertEqual(self.store.unenroll(station, {'node_id':node_id}), expected)
        with self.assertRaisesRegex(FleetError, 'invalid-token'):
            self.sync(station, 'PICO')
        self.assertEqual(self.store.resources(self.project)['resources'], [])
        self.assertEqual([row['node_id'] for row in self.store.resources(self.other)['resources']], [peer_id])
        self.assertEqual(self.store.result(self.project, allocation_id, operation['id'])['command']['result'],
                         {'released':True})

    def test_confine_handles_and_preserve_cleanup_in_recovery(self):
        node, _ = self.node('rack')
        self.sync(node, 'S')
        aid = self.allocate()['id']
        claim, = self.sync(node, 'S')
        self.assertEqual(claim['args']['capabilities'], ['serial'])
        self.assertEqual(claim['valid_until'], self.now + 60)
        self.sync(node, 'S', False, [self.receipt(claim)])
        with self.assertRaisesRegex(FleetError, 'handle-not-in-allocation'):
            self.command(aid, 'foreign-session', 'terminal-write', {'session_id':'foreign', 'text':'x'})
        operation = self.command(aid, 'create-console', 'terminal-open', {'channel':'serial'})
        opened, = self.sync(node, 'S', False)
        self.sync(node, 'S', False, [self.receipt(opened, result={'session_id':'owned', 'execution_lease':{'token':'private'}})])
        self.assertEqual(self.store.result(self.project, aid, operation['id'])['command']['result'], {'session_id':'owned'})
        pending = self.command(aid, 'read-before-expiry', 'terminal-read', {'session_id':'owned'})
        self.now += 65
        with self.assertRaisesRegex(FleetError, 'allocation-expired'):
            self.command(aid, 'read-after-expiry', 'terminal-read', {'session_id':'owned'})
        closed = self.command(aid, 'close-after-expiry', 'terminal-close', {'session_id':'owned'})
        message, = self.sync(node, 'S', False)
        self.assertEqual((message['command_id'], message['valid_until']), (closed['id'], 0))
        self.assertEqual(self.store.result(self.project, aid, pending['id'])['command']['status'], 'failed')
        with self.assertRaisesRegex(FleetError, 'allocation-not-active'):
            self.command(aid, 'write-after-expiry', 'terminal-write', {'session_id':'owned', 'text':'x'})

    def test_stale_unsent_claim_moves_to_another_station(self):
        rack, _ = self.node('rack', 'rack')
        desk, _ = self.node('desk')
        self.sync(rack, 'A')
        lease = self.allocate()
        self.now += 100
        msg, = self.sync(desk, 'B')
        self.assertEqual((msg['allocation_id'], msg['resource_id']), (lease['id'], 'B'))
        self.assertEqual(self.sync(rack, 'A'), [])

    def test_undelivered_claim_rechecks_capabilities_and_model(self):
        station, _ = self.node('rack', 'rack')
        self.sync(station, 'A')
        aid = self.store.allocate(self.project, {'request_id':'usb-console-build', 'capabilities':['serial'],
                                                'model':'Pico'})['allocation']['id']
        resource = {'id':'A', 'serial':'A', 'model':'Pico', 'connection_id':'uart-2', 'available':True}
        for change in ({'capabilities':['flash']}, {'capabilities':['serial'], 'model':'Different'}):
            reply = self.store.sync(station, {'resources':[{**resource, **change}], 'paused':False, 'receipts':[]})
            self.assertEqual(reply['commands'], [])
            self.assertEqual(self.store.allocation(self.project, aid)['allocation']['state'], 'queued')
        message, = self.sync(station, 'A')
        self.assertEqual(message['allocation_id'], aid)

    def test_node_retirement_fences_until_confirmed_and_lists_empty_nodes(self):
        station, nid = self.node('personal')
        self.sync(station, None)
        self.assertEqual(self.store.nodes(self.other)['nodes'], [])
        self.assertTrue(self.store.nodes(self.project)['nodes'][0]['online'])
        self.sync(station, 'S')
        aid = self.allocate()['id']
        self.sync(station, 'S')  # Claim sent, response unknown.
        self.store.revoke_node(nid)
        self.assertTrue(self.store.nodes(self.project)['nodes'][0]['revoked'])
        self.assertEqual(self.store.allocation(self.project, aid)['allocation']['state'], 'recovery')
        with self.assertRaisesRegex(FleetError, 'invalid-token'):
            self.sync(station, 'S')
        other_station, _ = self.node('rack', 'rack', project='other-team')
        self.sync(other_station, 'S')
        next_id = self.store.allocate(self.other, {'request_id':'foreign-job-1'})['allocation']['id']
        self.assertEqual(self.sync(other_station, 'S'), [])
        with self.assertRaisesRegex(FleetError, 'confirm-stopped'):
            self.store.resolve_retired(aid, 'no confirmation')
        self.store.resolve_retired(aid, 'Confirmed the original process stopped in this fixture', stopped=True)
        msg, = self.sync(other_station, 'S')
        self.assertEqual(msg['allocation_id'], next_id)

    def test_last_project_credential_revocation_requests_station_release(self):
        station, _ = self.node('personal')
        self.sync(station, 'S')
        aid = self.allocate()['id']
        claim, = self.sync(station, 'S')
        self.sync(station, 'S', False, [self.receipt(claim)])
        token_id, = self.store.token_ids('devices')
        self.store.revoke_token('devices', token_id)
        with self.assertRaisesRegex(FleetError, 'invalid-token'):
            self.store.allocation(self.project, aid)
        replacement = self.store.project_token('devices')
        self.assertEqual(self.store.allocation(replacement, aid)['allocation']['state'], 'releasing')
        release, = self.sync(station, 'S', False)
        self.assertEqual(release['kind'], 'release')
        self.sync(station, 'S', False, [self.receipt(release, 'busy')])
        self.assertEqual(self.store.allocation(replacement, aid)['allocation']['state'], 'recovery')

    def test_zipapp_embeds_web_and_works_without_checkout(self):
        package = Path(self.temp.name) / 'decklab-center.pyz'
        build(package)
        first = package.read_bytes()
        build(package)
        self.assertEqual(first, package.read_bytes())
        from decklab_fleet import __version__
        self.assertEqual(subprocess.check_output([sys.executable, '-I', str(package), '--version'],
                                                 cwd=self.temp.name, text=True).strip(), __version__)
        process = subprocess.Popen([sys.executable, '-I', str(package), '--db', str(self.path), 'serve', '--port', '0'],
                                   cwd=self.temp.name, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        try:
            line = queue.Queue()
            threading.Thread(target=lambda: line.put(process.stdout.readline()), daemon=True).start()
            address = line.get(timeout=10).strip().split()[-1]
            port = int(address.rsplit(':', 1)[-1])
            conn = http.client.HTTPConnection('127.0.0.1', port, timeout=5)
            try:
                conn.request('GET', '/')
                response = conn.getresponse()
                self.assertEqual(response.status, 200)
                self.assertIn(b'<html', response.read())
            finally:
                conn.close()
        finally:
            process.terminate()
            process.communicate(timeout=5)

    def test_http_server_auth_and_outbound_mailbox(self):
        with FleetHTTP(('127.0.0.1', 0), self.store) as server:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                def call(method, path, token=None, payload=None, **headers):
                    conn = http.client.HTTPConnection(*server.server_address)
                    if token:
                        headers['Authorization'] = 'Bearer ' + token
                    if payload is not None:
                        headers['Content-Type'] = 'application/json'
                    try:
                        conn.request(method, path, None if payload is None else json.dumps(payload), headers)
                        response = conn.getresponse()
                        return response.status, json.loads(response.read())
                    finally:
                        conn.close()
                self.assertEqual(call('GET','/healthz')[0], 200)
                self.assertEqual(call('GET','/api/fleet/resources')[0], 401)
                self.assertEqual(call('GET','/api/fleet/resources',self.project,Origin='https://example.test')[0], 403)
                self.assertEqual(call('GET','/healthz',Host='another.example.test')[0], 421)
                path = '/api/fleet/allocations'
                code, result = call('POST',path,self.project,{'request_id':'pipeline-json','model':'Pico'})
                self.assertEqual(code, 200)
                aid = result['allocation']['id']
                self.assertEqual(call('GET',path+'/'+aid,self.other)[0], 404)
                self.assertEqual(call('GET',path+'/'+aid+'/commands',self.project)[1], {'commands':[]})
            finally:
                server.shutdown()
                thread.join()
