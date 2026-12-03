from contextlib import nullcontext
from pathlib import Path
from types import SimpleNamespace
import tempfile
import unittest
from unittest.mock import Mock, patch

from decklab_core.flash_runner import FlashBinding
from decklab_core.ramboot_tasks import K3_PICO_MODEL, _run, start
from decklab_core.tasks import TaskError


class RAMBootTaskTests(unittest.TestCase):
    def test_native_k1_ram_boot_advertises_only_verified_bootrom_preparation(self):
        from decklab_core.flash_loaders import K1_RAM_BOOT_PROTOCOL
        from decklab_core.native_ram_boot import ram_boot_reason

        profile = {'id': 'auto-spacemit-gpt-v1', 'chip_family': 'k1'}
        binding = SimpleNamespace(serial='verified', argv=('fixture',), device={'usb_address': 5},
                                  profile_data={**profile, 'bootrom_identity': {'version-IC': 'K1'}})
        bootrom = {'mode': 'bootrom', 'preparable': True, 'supported': True}
        with patch('decklab_core.ramboot_tasks.availability', return_value='') as availability:
            self.assertEqual(ram_boot_reason(binding, bootrom, 'web'), '')
            availability.assert_called_once_with(binding.profile_data, 'web', binding.argv)
            availability.reset_mock()
            binding.profile_data = {**profile, 'ram_loader_protocol': K1_RAM_BOOT_PROTOCOL}
            self.assertIsNone(ram_boot_reason(binding, {'mode': 'loader', 'supported': True}, 'web'))
            availability.assert_not_called()

    def test_ram_boot_passes_verified_serial_when_loader_moves_to_superspeed(self):
        manager = Mock()
        manager.store.has_conflict.return_value = False
        manager.artifacts.open.return_value = nullcontext()
        actions = SimpleNamespace(manager=manager, store=Mock())
        executor = Mock()
        executor.image_guard.return_value = nullcontext()
        executor.ram_boot_workspace.return_value = {'workspace': '/tmp/plan', 'execution_profile': {}}
        binding = FlashBinding(
            serial='verified', binding_revision=1, profile='k3', profile_data={'bootrom_identity': True},
            control=None, console=None, endpoint='', argv=(),
            device={'port_path': [3, 4, 2], 'usb_address': 5},
            target_id='target', target_generation='rom-generation',
        )
        executor.execution_binding.return_value = binding
        final = {'port_path': [2, 3, 2], 'usb_address': 6}
        executor.prepare.return_value = {
            'final_device': final, 'final_identity': {'serialno': 'verified', 'eeprom-serial': 'verified'},
        }
        executor.ram_boot.side_effect = [
            {'model': K3_PICO_MODEL, 'serial': 'verified', 'ram_bytes': 8 << 30},
            {'handoff': 'acknowledged'},
        ]
        discovery = Mock()
        discovery.accept_eeprom_identity.return_value = 'verified'
        discovery.get.return_value = {'document': {'device': binding.device}}
        with (patch('decklab_core.ramboot_tasks._discovery', return_value=discovery),
              patch('decklab_core.board_ownership.ownership_for'),
              patch('decklab_core.ramboot_tasks._prepare', return_value={'files': {}})):
            result = _run(actions, executor, binding, 'verified',
                          {'id': 'image', 'name': 'image.zip', 'sha256': '1' * 64},
                          Mock(id='task'), 'attempt', Mock())
        discovery.accept_prepared_target.assert_called_once_with(
            'target', 'rom-generation', final, 'task', 'attempt',
            expected_serial='verified', board_serial='verified',
        )
        self.assertEqual(result['handoff'], 'acknowledged')

    def test_mcp_ram_boot_requires_a_verified_usb_identity(self):
        manager = Mock()
        manager._flash_plans_lock = nullcontext()
        actions = SimpleNamespace(manager=manager, store=Mock(), _device=Mock(return_value=SimpleNamespace(serial='')),
                                  _target=Mock(return_value=(SimpleNamespace(profile_data={}), Mock())))
        actions.store.find_request.return_value = None
        with patch('decklab_core.ramboot_tasks._services'):
            result = start(actions, {'target_id': 'target'}, 'agent:external')
        self.assertEqual(result.status, 403)
        manager.artifacts.get.assert_not_called()

    def test_sealed_source_stays_claimed_if_helper_stop_is_unconfirmed(self):
        with tempfile.TemporaryDirectory() as root:
            manager = Mock()
            actions = SimpleNamespace(manager=manager, store=Mock())
            executor = Mock(root=Path(root))
            executor.image_guard.return_value = nullcontext()
            executor._directory.return_value = Path(root)
            executor.ram_boot.return_value = {'model': K3_PICO_MODEL, 'serial': 'verified', 'ram_bytes': 8 << 30}
            serial = 'verified'
            binding = SimpleNamespace(target_id='target', target_generation='generation',
                                      profile_data={}, device={'usb_address': 2})
            discovery = Mock()
            discovery.get.return_value = {'document': {'device': binding.device}}
            context = Mock(id='task')
            maintenance = Mock()
            row = {'id': 'sealed-source', 'sha256': '1' * 64}
            manager.artifacts.open.return_value = nullcontext()
            manager.store.has_conflict.return_value = False
            error = TaskError('helper is still running')
            error.cleanup_confirmed = False
            with patch('decklab_core.ramboot_tasks._discovery', return_value=discovery),                  patch('decklab_core.board_ownership.ownership_for'),                  patch('decklab_core.ramboot_tasks._prepare', side_effect=error):
                with self.assertRaisesRegex(TaskError, 'helper is still running'):
                    _run(actions, executor, binding, serial, row, context, 'attempt', maintenance)
            manager.artifacts.claim.assert_called_once_with(row['id'], context.id, 'web', None)
            manager.artifacts.open.assert_called_once_with(row['id'], 'web', None, task_id=context.id)
            manager.artifacts.finish_claim.assert_not_called()
            actions.store.update_details.assert_called_with(context.id, {'recovery_required': True})
            maintenance.release.assert_called_once_with(context.id, confirmed=False)
            executor.cleanup_plan.assert_not_called()
