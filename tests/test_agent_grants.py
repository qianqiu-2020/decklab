"""Revocable agent credentials never store their plaintext token."""
from pathlib import Path
import tempfile
import unittest

from decklab_core.agent_grants import AgentGrantStore, GrantRevoked


class AgentGrantTests(unittest.TestCase):
    def test_operator_delegates_own_or_lower_role_and_downgrade_revokes_only_excess(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        _, operator = store.invite_collaborator('Operator', 'operator', True, 3600)
        active, _ = store.issue('device', 'BOARD1', issuer=operator['id'])
        read_only, _ = store.issue('all', issuer=operator['id'], role='observer')
        with self.assertRaisesRegex(GrantRevoked, '不能超过'):
            store.issue('all', issuer=operator['id'], role='maintainer')
        self.assertEqual(store.lookup(active)['role'], 'operator')
        self.assertEqual(store.lookup(read_only)['role'], 'observer')
        self.assertTrue(store.change_collaborator(operator['id'], name='Operator', role='observer', delegate=True))
        self.assertIsNone(store.lookup(active))
        self.assertEqual(store.lookup(read_only)['role'], 'observer')

    def test_administrator_session_is_revocable_and_bound_to_password(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token = store.open_admin_session('old fixture password')
        self.assertTrue(store.admin_session(token, 'old fixture password'))
        self.assertFalse(store.admin_session(token, 'new fixture password'))
        store.close_admin_session(token)
        self.assertFalse(store.admin_session(token, 'old fixture password'))

    def test_named_web_collaborators_keep_independent_permissions_and_agent_credentials(self):
        with tempfile.TemporaryDirectory() as folder:
            path = str(Path(folder) / 'grants.sqlite3')
            store = AgentGrantStore(path)
            first, maintainer = store.invite_collaborator('同事甲', 'maintainer', True, 3600)
            second, observer = store.invite_collaborator('同事乙', 'observer', False, 3600)
            child_token, child = store.issue('device', 'SN1', name='甲的调试 Agent', issuer=maintainer['id'])
            self.assertEqual(child['expires'], maintainer['expires'])
            self.assertIsNone(store.revoke_request(child['id'], issuer=observer['id']))
            self.assertEqual(store.list(maintainer['id'])[0]['name'], '甲的调试 Agent')
            self.assertEqual(store.list(observer['id']), [])
            store.close()
            with self.subTest('credentials do not persist in plaintext'):
                for secret in (first, second, child_token):
                    self.assertNotIn(secret.encode(), Path(path).read_bytes())
            store = AgentGrantStore(path)
            try:
                self.assertEqual(store.collaborator(second), observer)
                self.assertEqual(store.collaborator(first), maintainer)
                self.assertTrue(store.change_collaborator(maintainer['id'], name='同事甲', role='operator'))
                self.assertEqual(store.collaborator(first)['role'], 'operator')
                self.assertIsNone(store.lookup(child_token))
                self.assertEqual(store.pending_revocations()[0]['id'], child['id'])
                with self.assertRaises(GrantRevoked):
                    store.issue('all', issuer=maintainer['id'])
                self.assertTrue(store.change_collaborator(observer['id'], revoke=True))
                self.assertIsNone(store.collaborator(second))
                self.assertIsNotNone(store.collaborator(first))
            finally:
                store.close()

    def test_persistent_device_grant_revoke_and_no_expiry_default(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'grants.sqlite3'
            first = AgentGrantStore(str(path))
            token, issued = first.issue('device', 'SN1')
            self.assertIsNone(issued['expires'])
            self.assertNotIn(token, repr(first.list()))
            first.close()
            self.assertNotIn(token.encode(), path.read_bytes())

            second = AgentGrantStore(str(path))
            self.assertEqual(second.lookup(token)['serial'], 'SN1')
            self.assertEqual(second.revoke(issued['id']), issued['actor'])
            self.assertIsNone(second.lookup(token))
            self.assertIsNone(second.revoke(issued['id']))
            second.close()

    def test_all_device_grant_has_independent_actor(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(Path(folder) / 'grants.sqlite3'))
            first_token, first = store.issue('all')
            second_token, second = store.issue('all')
            self.assertNotEqual(first_token, second_token)
            self.assertNotEqual(first['actor'], second['actor'])
            self.assertEqual(store.lookup(first_token)['scope'], 'all')
            store.close()

    def test_connection_grant_persists_attachment_without_inventing_serial(self):
        with tempfile.TemporaryDirectory() as folder:
            path = str(Path(folder) / 'grants.sqlite3')
            store = AgentGrantStore(path)
            token, grant = store.issue('connection', key='unprovisioned-usb', connection_id='attachment-1')
            self.assertEqual((grant['scope'], grant['serial'], grant['key'], grant['connection_id']),
                             ('connection', '', 'unprovisioned-usb', 'attachment-1'))
            store.close()
            store = AgentGrantStore(path)
            try:
                self.assertEqual(store.lookup(token), grant)
                store.revoke(grant['id'])
                self.assertIsNone(store.lookup(token))
            finally:
                store.close()

    def test_connection_grant_requires_both_target_fields(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        for target in ({}, {'key': 'port'}, {'connection_id': 'attachment'},
                       {'key': 'port', 'connection_id': 'x' * 81}):
            with self.subTest(target=target), self.assertRaises(ValueError):
                store.issue('connection', **target)
