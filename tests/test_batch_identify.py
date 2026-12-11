"""Batch identification: the owner channel and the collector worker, all mocked."""
from pathlib import Path
from types import SimpleNamespace
import tempfile
import unittest
from unittest.mock import Mock, patch


TASK = 'a' * 24


def _owner(directory):
    from decklab_core.native_registry_owner import NativeRegistryOwner
    owner = NativeRegistryOwner('gateway', SimpleNamespace(path=Path(directory) / 'station.lock'), 17)
    owner._proc = Mock()
    owner._runtime = 'station'
    owner._runtime_taken = True
    return owner


class IdentifyBatchChannelTests(unittest.TestCase):
    def call(self, replies, *calls):
        with tempfile.TemporaryDirectory() as directory:
            owner = _owner(directory)
            with patch.object(owner, '_attachment_loss', return_value=None), \
                    patch.object(owner, '_dispatch', side_effect=replies) as dispatch, \
                    patch.object(owner, '_fail_channel') as abort:
                results = []
                for action, params in calls:
                    try:
                        results.append(owner.identify_batch(action, **params))
                    except Exception as error:  # noqa: BLE001 - the test inspects it
                        results.append(error)
                return results, dispatch, abort

    def test_actions_reach_the_identify_batch_operation(self):
        results, dispatch, abort = self.call([
            {'version': 1, 'status': 200, 'identify_batch': {}},
            {'version': 1, 'status': 200, 'identify_batch': {'task_id': TASK, 'replayed': False}},
            {'version': 1, 'status': 200, 'identify_batch': {'proceed': True}},
            {'version': 1, 'status': 200, 'identify_batch': {'changed': True}},
            {'version': 1, 'status': 200, 'identify_batch': {'identity_conflicts': ['SN-EXAMPLE-1']}},
        ], ('match', {}), ('accept', {}), ('prepare-slot', {'task_id': TASK, 'slot': 0}),
            ('controller', {'task_id': TASK}), ('commit', {'task_id': TASK}))
        self.assertEqual(results[0], {})
        self.assertEqual(results[1], {'task_id': TASK, 'replayed': False})
        self.assertEqual(results[2], {'proceed': True})
        self.assertEqual(results[4]['identity_conflicts'], ['SN-EXAMPLE-1'])
        sent = [call.args[0] for call in dispatch.call_args_list]
        self.assertEqual({request['operation'] for request in sent}, {'identify-batch'})
        self.assertEqual([request['action'] for request in sent],
                         ['match', 'accept', 'prepare-slot', 'controller', 'commit'])
        abort.assert_not_called()

    def test_known_refusals_keep_the_channel_open(self):
        from decklab_core.tasks import TaskError
        results, _, abort = self.call([
            {'version': 1, 'status': 409, 'detail': 'task cancelled'},
            {'version': 1, 'status': 423, 'detail': 'station USB enumeration is in use by another identification or flash task',
             'blocking_task_id': 'b' * 24},
            {'version': 1, 'status': 429, 'detail': 'too many active tasks'},
        ], ('finish-slot', {'task_id': TASK}), ('accept', {'worker_capacity': {'active': 0, 'limit': 4}}),
            ('accept', {'worker_capacity': {'active': 4, 'limit': 4}}))
        self.assertIsInstance(results[0], TaskError)
        self.assertEqual((results[0].status, str(results[0])), (409, 'task cancelled'))
        self.assertEqual((results[1].status, results[1].blocking_task_id), (423, 'b' * 24))
        self.assertEqual(results[2].status, 429)
        abort.assert_not_called()

    def test_a_malformed_mutation_reply_closes_the_channel(self):
        from decklab_core.tasks import RegistryOutcomeUnknown
        _, _, abort = self.call([
            {'version': 1, 'status': 200, 'identify_batch': {'receipt': 'not-a-receipt'}},
        ], ('bind-slot', {'task_id': TASK}))
        abort.assert_called()
        results, _, _ = self.call([{'version': 1, 'status': 503}], ('bind-slot', {'task_id': TASK}))
        self.assertIsInstance(results[0], RegistryOutcomeUnknown)

    def test_python_registry_mode_has_no_batch_channel(self):
        from decklab_core.tasks import RegistryUnavailable
        with tempfile.TemporaryDirectory() as directory:
            owner = _owner(directory)
            owner._runtime = 'desktop'
            with self.assertRaises(RegistryUnavailable):
                owner.identify_batch('match', actor='web')


if __name__ == '__main__':
    unittest.main()
