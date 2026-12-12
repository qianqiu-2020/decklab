import tempfile
import threading
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from decklab_core import usb_topology
from decklab_core.board_usage import BoardUsageSampler, usage_sample
from decklab_core.devices import Manager
from decklab_core.storage import Store
from decklab_core.tasks import TaskError


class UsbTopologyTests(unittest.TestCase):
    def test_board_usage_reads_cpu_delta_and_memory_and_root_capacity(self):
        sample = usage_sample({'cpu_before': '1000 640', 'cpu_after': '1100 670',
                               'mem': '4096 3072', 'disk': '1000 610'}, 42)
        self.assertEqual(sample, {'cpu': 70, 'memory': {'percent': 25, 'used_kib': 1024, 'total_kib': 4096},
                                  'disk': {'percent': 61, 'used_kib': 610, 'total_kib': 1000},
                                  'sampled_at': 42, 'source': 'adb'})
        self.assertEqual(usage_sample({'cpu_before':'100 10', 'cpu_after':'100 10', 'mem':'0 4',
                                       'disk':'invalid'}, 42), {})

    def test_cpu_uses_online_capacity_and_keeps_core_types(self):
        k3 = {'cpu_before':'1000 640 16', 'cpu_after':'1100 738 16', 'cpu_models':'X100:8 A100:8'}
        self.assertEqual(usage_sample(k3, 42)['cpu_cores'],
                         {'used':0.32, 'total':16, 'models':[{'name':'X100','count':8},{'name':'A100','count':8}]})
        k1 = dict(k3, cpu_before='1000 640 8', cpu_after='1100 738 8', cpu_models='X60:8')
        self.assertEqual(usage_sample(k1, 42)['cpu_cores'],
                         {'used':0.16, 'total':8, 'models':[{'name':'X60','count':8,'used':0.16,'percent':2.0}]})
        limited = dict(k3, cpu_before='1000 640 8', cpu_after='1100 738 8')
        self.assertEqual(usage_sample(limited, 42)['cpu_cores'], {'used':0.16,'total':8,'models':[]})
        self.assertNotIn('cpu_cores', usage_sample(dict(k3, cpu_after='1100 738 8'),42))

    def test_cpu_samples_each_cluster_and_keeps_independent_trends(self):
        facts = {'cpu_before': '2000 1200 16', 'cpu_after': '3600 2160 16', 'cpu_models': 'X100:8 A100:8'}
        for core in range(16):
            facts[f'cpu_type_{core}'] = 'X100' if core % 2 == 0 else 'A100'
            facts[f'cpu_before_core_{core}'] = '125 75'
            facts[f'cpu_after_core_{core}'] = '225 115' if core % 2 == 0 else '225 155'
        sample = usage_sample(facts, 4000)
        self.assertEqual(sample['cpu_cores'], {'used':6.4, 'total':16, 'models':[
            {'name':'X100','count':8,'used':4.8,'percent':60.0},
            {'name':'A100','count':8,'used':1.6,'percent':20.0}
        ]})
        sampler = BoardUsageSampler()
        sampler.record('one', sample)
        with patch('decklab_core.board_usage.time.time', return_value=4000):
            self.assertEqual(sampler.snapshot('one')['trend'],
                             [[4000, 40.0, None, None, {'X100':60.0,'A100':20.0}]])
        del facts['cpu_after_core_15']
        self.assertNotIn('percent', usage_sample(facts, 4000)['cpu_cores']['models'][1])

    def test_trend_is_serial_scoped_and_drops_points_older_than_an_hour(self):
        sampler = BoardUsageSampler()
        for timestamp in (399, 400, 1000, 3990):
            sampler.record('one', {'sampled_at':timestamp, 'cpu_cores':{'used':0.32,'total':16}})
        sampler.record('two', {'sampled_at':3890, 'cpu':50})
        with patch('decklab_core.board_usage.time.time', return_value=4000):
            self.assertEqual(sampler.snapshot('one')['trend'], [[400,2.0,None,None],
                             [1000,2.0,None,None], [3990,2.0,None,None]])
            self.assertEqual(sampler.snapshot('two')['trend'], [[3890,50,None,None]])
            self.assertEqual(sampler.snapshot('missing'), {})

    def test_usage_history_survives_restart_and_expires_after_seven_days(self):
        now = 1800000000
        with tempfile.TemporaryDirectory() as root, patch(
                'decklab_core.board_usage.time.time', return_value=now):
            path = Path(root) / 'boards.db'
            store = Store(path)
            for serial in ('one', 'two'):
                store.bind({'serial': serial}, f'/fake/{serial}', f'/dev/{serial}')
            sampler = BoardUsageSampler(store)
            times = [now - days * 86400 for days in (8, 7, 2, .5, 0)]
            for at in times:
                sampler.record('one', {'sampled_at': at, 'cpu': 42.25})
            sampler.record('two', {'sampled_at': now, 'cpu': 97})
            store.close()

            reopened = Store(path)
            self.addCleanup(reopened.close)
            sampler = BoardUsageSampler(reopened)
            self.assertEqual(sampler.snapshot('one')['trend'], [[now, 42.25, None, None]])
            self.assertEqual([row[0] for row in sampler.history_window('one', 'day')['usage']['trend']],
                             times[-2:])
            self.assertEqual([row[0] for row in sampler.history_window('one', 'week')['usage']['trend']],
                             times[1:])
            sampler.tick(SimpleNamespace(store=reopened), [])
            self.assertEqual(len(reopened.board_usage_samples('one', 0, now, 10)), 4)
            self.assertEqual(sampler.history_window('two', 'week')['usage']['cpu'], 97)

    def test_usage_falls_back_through_verified_ssh_and_idle_serial(self):
        sampler = BoardUsageSampler()
        device = SimpleNamespace(serial='sample', connection_id='current', present=True,
                                 stop=threading.Event(), board=SimpleNamespace(),
                                 probe_info={'ips': ['eth0 192.0.2.30/24']}, console=Mock())
        device.board.connection = device
        manager = SimpleNamespace(stopping=threading.Event(),
                                  store=SimpleNamespace(has_conflict=lambda _: False))
        boot = 'abcdabcd-0000-0000-0000-000000000001'
        sample = {'sampled_at':1000, 'cpu':10}
        output = f'serial=sample\nboot_id={boot}\nmem=4096 3072\nhost_key_1=ssh-ed25519 AAAA board\n'
        device.console.run_idle_command.return_value = True, output
        with patch('decklab_core.board_usage.time.time', return_value=1000), \
                patch('decklab_core.board_usage.sample_over_ssh', return_value=dict(sample, source='ssh')) as ssh:
            sampler.collect_fallback(manager, device, 'sample', 'current')
            self.assertEqual(sampler.snapshot('sample')['source'], 'ssh')
            self.assertEqual(ssh.call_args.args[4], (boot, 'ssh-ed25519 AAAA board'))
            self.assertEqual(device.console.run_idle_command.call_args.kwargs,
                             {'expected_connection': 'current', 'private': True})
            device.console.run_idle_command.reset_mock()
            sampler.collect_fallback(manager, device, 'sample', 'current')
            device.console.run_idle_command.assert_not_called()
            ssh.return_value = {}
            sampler.collect_fallback(manager, device, 'sample', 'current')
            self.assertEqual(sampler.snapshot('sample')['source'], 'serial')
            self.assertEqual(sampler.snapshot('sample')['memory']['percent'], 25)
            device.connection_id = 'other'
            ssh.reset_mock()
            sampler.collect_fallback(manager, device, 'sample', 'current')
            ssh.assert_not_called()

    def test_ssh_sample_rejects_a_mismatched_identity_and_uses_pinned_keys(self):
        from contextlib import nullcontext
        from decklab_core.board_usage import sample_over_ssh

        boot = 'abcdabcd-0000-0000-0000-000000000001'
        credentials = ('user', 'secret', True)
        check = Mock()
        args = (Mock(), Mock(), 'sample', '192.0.2.30', (boot, 'test public key'), check)
        with patch('decklab_core.ssh_command.board_login', return_value=credentials), \
                patch('decklab_core.ssh_command.verified_channel', return_value=nullcontext(['ssh'])) as channel, \
                patch('decklab_core.board_usage.subprocess.run') as run:
            run.return_value = SimpleNamespace(returncode=0, stdout=f'serial=sample\nboot_id={boot}\nmem=4096 3072\n')
            self.assertEqual(sample_over_ssh(*args)['source'], 'ssh')
            channel.assert_called_once_with('192.0.2.30', 'test public key', credentials, check)
            self.assertIn(boot, run.call_args.args[0][-1])
            run.return_value.stdout = run.return_value.stdout.replace('serial=sample', 'serial=another')
            self.assertEqual(sample_over_ssh(*args), {})
            channel.side_effect = TaskError('host key mismatch')
            self.assertEqual(sample_over_ssh(*args), {})
            self.assertEqual(run.call_count, 2)

    def test_physical_connectors_group_companion_buses_and_keep_direct_serial_separate(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for bus, speed in ((4, '5000'), (9, '480')):
                node = root / f'usb{bus}'
                node.mkdir()
                (node / 'speed').write_text(speed)
                (node / 'maxchild').write_text('9')
            devices = {
                '4-2': 4, '4-2.1': 0, '9-5': 5, '9-5.5': 0,
                '4-4': 4, '4-4.4': 4, '4-4.4.4': 4,
                '9-9': 4, '9-9.4': 4, '9-9.4.4': 4, '9-7': 0, '9-9.4.2': 0,
                '4-5': 4,
            }
            for address, (path, ports) in enumerate(devices.items(), 2):
                node = root / path
                node.mkdir()
                values = {'devnum': str(address), 'idVendor': '1234', 'idProduct': '5678', 'bcdDevice': '0100',
                          'speed': '12' if path == '9-7' else '5000' if path.startswith('4-') else '480',
                          'maxchild': str(ports), 'bDeviceClass': '11' if path == '9-5.5' else '00'}
                for name, value in values.items():
                    (node / name).write_text(value)
            net = root / '4-2.1:1.0/net/enxdock'
            net.mkdir(parents=True)
            for index, ports in enumerate((((4, 2), (9, 5)), ((4, 4), (9, 9)))):
                connector = root / f'port{index}'
                connector.mkdir()
                for bus, port in ports:
                    hub_port = root / f'{bus}-0:1.0/usb{bus}-port{port}'
                    hub_port.mkdir(parents=True)
                    (hub_port / 'connector').symlink_to(connector)
            peer = root / '4-0:1.0/usb4-port1'
            peer.mkdir()
            port = root / '9-0:1.0/usb9-port1'
            port.mkdir()
            (port / 'peer').symlink_to(peer)
            direct = SimpleNamespace(key='direct', snapshot=lambda: {
                'key': 'direct', 'label': 'Direct', 'serial': 'SN', 'alive': True})
            manager = SimpleNamespace(all_devices=lambda: [direct], refresh_flash_presence=Mock())
            wiring = {'serial': {'state': 'identified', 'device': '/dev/ttyUSB1', 'path': '9-7'}}
            def snapshot():
                with patch.object(usb_topology, 'USB_DEVICES', root), \
                     patch.object(usb_topology, 'device_wiring', return_value=wiring), \
                     patch.object(usb_topology.sys, 'platform', 'linux'):
                    return usb_topology.usb_tree(manager)

            tree = snapshot()
            hub = tree['physical'][1]
            self.assertEqual({path: tree['port_protocols'][path] for path in ('9-7', '9-1', '9-9', '4-4.4.1', '9-9.4.2')},
                             {'9-7': 480, '9-1': 5000, '9-9': 5000, '4-4.4.1': 5000, '9-9.4.2': 480})
            self.assertEqual(next(node['speed_mbps'] for node in tree['buses'][1]['children']
                                  if node['path'] == '9-7'), 12)
            slots = hub.pop('slots')
            self.assertEqual(len(slots), 10)
            self.assertEqual([row['port'] for row in slots if row['device_path']], ['4.2'])
            self.assertEqual(slots[0], {'port': '1', 'paths': ['4-4.1', '9-9.1'], 'device_path': ''})
            self.assertEqual(tree['physical'], [
                {'kind': 'dock', 'connector': 'port0', 'paths': ['4-2', '9-5'], 'network': ['enxdock']},
                {'kind': 'hub', 'connector': 'port1', 'paths': ['4-4', '9-9'], 'network': [], 'downstream_ports': 10},
                {'kind': 'hub', 'connector': '', 'paths': ['4-5'], 'network': [], 'downstream_ports': 4},
                {'kind': 'direct_serial', 'paths': ['9-7']},
            ])

            # The same companion hubs may have firmware port locations but no
            # peer or Type-C links when the host uses separate controllers.
            for bus, port in ((4, 4), (9, 9)):
                hub_port = root / f'{bus}-0:1.0/usb{bus}-port{port}'
                (hub_port / 'connector').unlink()
                (hub_port / 'connect_type').write_text('hotplug\n')
                (hub_port / 'location').write_text('0x80000004\n')
            observed = snapshot()
            coupled = next(row for row in observed['physical'] if '4-4' in row['paths'])
            self.assertEqual(coupled['paths'], ['4-4', '9-9'])
            self.assertEqual(coupled['slots'], slots)
            self.assertEqual(observed['port_protocols']['9-9'], 5000)

            obsolete = root / '9-0:1.0/usb9-port1'
            (obsolete / 'connect_type').write_text('hotplug\n')
            (obsolete / 'location').write_text('0x80000004\n')
            self.assertFalse(any(row['paths'] == ['4-4', '9-9'] for row in snapshot()['physical']))
            (obsolete / 'location').unlink()

            (root / '9-9.4' / 'bcdDevice').write_text('9999')
            self.assertFalse(any(row['paths'] == ['4-4', '9-9'] for row in snapshot()['physical']))

    def test_usb_topology_discovers_adb_once_and_drops_changed_endpoints(self):
        for changed in (False, True):
            with self.subTest(changed=changed):
                device = SimpleNamespace(serial='BOARD', connection_id='uart-1', present=True, adb_wiring={})
                manager = SimpleNamespace(lock=threading.RLock(), board_registry=Mock(has_conflict=lambda serial: False),
                                          remember_adb_usb_path=Mock())
                generation = (42, 4, 0x1234, 0x5678)
                ports = {'2-1.1': generation, '2-1.2': (43, 5, 0x1234, 0x5678)}
                def observation(path):
                    return {'generation': ports[path]}
                def identify(*args, **kwargs):
                    if changed:
                        ports['2-1.1'] = (100, 10, 0x1234, 0x5678)
                    return {'serial': 'BOARD', 'boot_id': 'aabbccdd-1111-2222-3333-aabbccddeeff'}
                discovery = usb_topology.AdbWiringDiscovery()
                expected = dict(ports)
                with patch('decklab_core.platform_tools.adb_executable', return_value='adb'), \
                     patch('decklab_core.board_cases.adb_listing', return_value=(
                         'opaque device usb:2-1.1 transport_id:7\nother offline usb:2-1.2 transport_id:8\n')) as listing, \
                     patch('decklab_core.board_cases.usb_adb_interface', return_value=True), \
                     patch('decklab_core.board_cases.transport_identity', side_effect=identify) as identity, \
                     patch.object(usb_topology, 'usb_device', side_effect=observation):
                    self.assertEqual(discovery.refresh(manager, [device], expected), {'2-1.1':'device', '2-1.2':'offline'})
                    discovery.refresh(manager, [device], expected)
                    listing.assert_called_once()
                    identity.assert_called_once()
                if changed:
                    self.assertEqual(device.adb_wiring, {})
                    manager.remember_adb_usb_path.assert_not_called()
                else:
                    self.assertEqual(device.adb_wiring['generation'], generation)
                    manager.remember_adb_usb_path.assert_called_once_with('BOARD', '2-1.1')

    def test_tree_keeps_hub_parents_and_marks_only_current_board_bindings(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            bus = root / 'usb2'
            bus.mkdir()
            (bus / 'speed').write_text('5000')
            for path, product, address in (('2-3', 'Hub', 3), ('2-3.1', 'FTDI', 5), ('2-3.10', 'ADB device', 6)):
                node = root / path
                node.mkdir()
                (node / 'product').write_text(product)
                (node / 'devnum').write_text(str(address))
                (node / 'idVendor').write_text('18d1')
                (node / 'idProduct').write_text('0100')
                (node / 'speed').write_text('480')
            interface = root / '2-3.1:1.0'
            interface.mkdir()
            (interface / 'driver').symlink_to('/sys/example/ftdi_sio')
            board = SimpleNamespace(key='pico', present=True, snapshot=lambda: {
                'key': 'pico', 'label': 'Pico', 'serial': 'SN', 'connection_id': 'uart-session',
                'by_path': 'path', 'dev': '/dev/ttyUSB0', 'alive': True},
                flash_wiring={'state': 'last_verified', 'path': '2-3.10'})
            manager = SimpleNamespace(hardware=SimpleNamespace(board_tests={}), adb_usb_paths={'SN': '2-3.10'},
                                      all_devices=lambda: [board], refresh_flash_presence=Mock())
            with patch.object(usb_topology, 'USB_DEVICES', root), \
                 patch.object(usb_topology, 'serial_usb_path', return_value='2-3.1'), \
                 patch.object(usb_topology.sys, 'platform', 'linux'):
                board.adb_wiring = {'serial': 'SN', 'connection_id': 'uart-session', 'path': '2-3.10',
                                    'generation': usb_topology.usb_device('2-3.10')['generation']}
                tree = usb_topology.usb_tree(manager)
                self.assertTrue(tree['available'])
                self.assertEqual([row['bus'] for row in tree['buses']], [2])
                hub, = tree['buses'][0]['children']
                serial, adb = hub['children']
                self.assertEqual((hub['path'], serial['path'], adb['path']), ('2-3', '2-3.1', '2-3.10'))
                self.assertEqual(serial['drivers'], ['ftdi_sio'])
                self.assertEqual(serial['bindings'], [
                    {'kind': 'serial', 'key': 'pico', 'label': 'Pico', 'serial': 'SN',
                     'device': '/dev/ttyUSB0', 'state': 'identified'}])
                self.assertEqual([row['kind'] for row in adb['bindings']], ['adb'])
                self.assertEqual([row['kind'] for row in tree['recorded']], ['flash'])
                (root / '2-3.10' / 'devnum').write_text('7')
                tree = usb_topology.usb_tree(manager)
                self.assertEqual(tree['buses'][0]['children'][0]['children'][1]['bindings'], [])
                self.assertEqual([row['kind'] for row in tree['recorded']], ['adb', 'flash'])
                board.flash_wiring = {'state': 'verified', 'path': '2-3.10', 'mode': 'loader'}
                tree = usb_topology.usb_tree(manager)
                flash = tree['buses'][0]['children'][0]['children'][1]
                self.assertEqual([row['kind'] for row in flash['bindings']], ['flash'])
                self.assertEqual([(row['path'], row['kind']) for row in tree['recorded']], [('2-3.10', 'adb')])

    def test_serial_parent_uses_linux_bus_and_hub_hops(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            adapter = root / 'bus/usb3/3-4/3-4.2/3-4.2:1.0/ttyUSB2'
            adapter.mkdir(parents=True)
            tty = root / 'tty/ttyUSB2'
            tty.mkdir(parents=True)
            (tty / 'device').symlink_to(adapter)
            with patch.object(usb_topology, 'TTY_DEVICES', root / 'tty'), \
                 patch.object(usb_topology.sys, 'platform', 'linux'):
                self.assertEqual(usb_topology.serial_usb_path('/dev/ttyUSB2', ''), '3-4.2')
                self.assertEqual(usb_topology.serial_usb_path('/dev/ttyUSB3', ''), '')

    def test_verified_adb_position_remains_through_a_mode_change(self):
        manager = SimpleNamespace(hardware=SimpleNamespace(board_tests={'SN': {'usb_port': '2-3'}}),
                                  adb_usb_paths={'SN': '2-3.4'})
        snapshot = {'serial': 'SN', 'connection_id': 'current', 'dev': '', 'by_path': ''}
        generation = (1, 40, 0x18d1, 0x0100)
        device = SimpleNamespace(present=True, adb_wiring={
            'serial': 'SN', 'connection_id': 'current', 'path': '2-3.4', 'generation': generation})
        with patch.object(usb_topology, 'usb_device', return_value={
                'generation': generation, 'speed_mbps': 5000}) as usb:
            self.assertEqual(usb_topology.device_wiring(manager, device, snapshot)['adb'],
                             {'state': 'verified', 'current': True, 'path': '2-3.4', 'speed_mbps': 5000})
            usb.return_value['generation'] = (2, 41, 0x18d1, 0x0100)
            self.assertEqual(usb_topology.device_wiring(manager, device, snapshot)['adb'],
                             {'state': 'last_verified', 'current': False, 'path': '2-3.4'})
            snapshot['connection_id'] = 'next'
            usb.return_value['generation'] = generation
            self.assertFalse(usb_topology.device_wiring(manager, device, snapshot)['adb']['current'])
            device.present = False
            self.assertEqual(usb_topology.device_wiring(manager, device, snapshot)['adb'],
                             {'state': 'last_verified', 'current': False, 'path': '2-3.4'})
            device.present = True
            snapshot['connection_id'] = 'new'
            snapshot['serial'] = 'Replacement'
            self.assertEqual(usb_topology.device_wiring(manager, device, snapshot)['adb'], {'state': 'unverified', 'current': False})

    def test_new_collector_restores_only_the_latest_verified_adb_path_by_board(self):
        store = Store(':memory:')
        self.addCleanup(store.close)
        store.bind({'serial': 'SN', 'serial_source': 'fastboot'}, '', '', 'fixture')
        manager = Manager(store)
        self.addCleanup(manager.close)
        manager.remember_adb_usb_path('SN', '2-3.1')
        manager.remember_adb_usb_path('SN', '2-3.2')
        manager.remember_adb_usb_path('SN', '2-3.2')
        self.assertEqual(len([event for event in store.events('SN') if event['action'] == 'adb-usb-path']), 2)
        restarted = Manager(store)
        self.addCleanup(restarted.close)
        board = restarted.resolve('fixture')
        wiring = usb_topology.device_wiring(restarted, board, board.snapshot())
        self.assertEqual(wiring['adb'], {'state': 'last_verified', 'current': False, 'path': '2-3.2'})
        self.assertEqual(wiring['flash'], {'state': 'unknown', 'current': False})

    def test_pending_uart_is_current_before_identification(self):
        snapshot = {'dev': 'COM4', 'by_path': 'COM4', 'serial': ''}
        with patch.object(usb_topology, 'serial_usb_path', return_value=''):
            wiring = usb_topology.device_wiring(None, SimpleNamespace(), snapshot)
        self.assertTrue(wiring['serial']['current'])
        self.assertEqual(wiring['serial']['state'], 'unidentified')

    def test_windows_com_port_without_usb_location_does_not_invent_one(self):
        with patch.object(usb_topology.sys, 'platform', 'win32'):
            self.assertEqual(usb_topology.serial_usb_path('COM5', 'COM5'), '')
            self.assertEqual(usb_topology.serial_usb_path('COM5', 'usb-1-3.4:1.0'), '1-3.4')
