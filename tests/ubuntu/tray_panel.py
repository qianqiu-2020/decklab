"""A StatusNotifier host for test_ubuntu_tray.py. Run only on its private bus."""
import os
from pathlib import Path
import subprocess
import time

import gi

gi.require_version('Gdk', '3.0')
gi.require_version('Gtk', '3.0')
from gi.repository import Gdk, Gio, GLib, Gtk

WATCHER = 'org.kde.StatusNotifierWatcher'
TRAY = 'io.decklab.Tray'
MENU = 'com.canonical.dbusmenu'
SNI = 'org.kde.StatusNotifierItem'
bus = Gio.bus_get_sync(Gio.BusType.SESSION)
registrations = []
listener = Path('listener')
calls = Path('calls')
zh = os.environ['LANGUAGE'].startswith('zh')


def wait(predicate):
    deadline = time.monotonic() + 5
    while not predicate():
        assert time.monotonic() < deadline, predicate
        while GLib.MainContext.default().iteration(False):
            pass
        time.sleep(0.025)


def call(destination, path, interface, method, params=None):
    return bus.call_sync(destination, path, interface, method, params, None, Gio.DBusCallFlags.NO_AUTO_START,
                         2000, None).unpack()


def register(connection, sender, path, interface, method, args, invocation):
    registrations.append((sender, args.unpack()[0]))
    invocation.return_value(None)


def layout():
    result = call(TRAY, '/MenuBar', MENU, 'GetLayout', GLib.Variant('(iias)', (0, -1, [])))
    return [(item, props.get('label', ''), props.get('enabled', True)) for item, props, _ in result[1][2]
            if props.get('type') != 'separator']


def click(index):
    item, _, enabled = layout()[index]
    assert enabled
    call(TRAY, '/MenuBar', MENU, 'Event', GLib.Variant('(isvu)', (item, 'clicked', GLib.Variant('i', 0), 0)))


def own():
    return Gio.bus_own_name_on_connection(bus, WATCHER, Gio.BusNameOwnerFlags.DO_NOT_QUEUE, None, None)


info = Gio.DBusNodeInfo.new_for_xml(f'''<node><interface name="{WATCHER}">
  <method name="RegisterStatusNotifierItem"><arg type="s" direction="in"/></method>
</interface></node>''')
bus.register_object('/StatusNotifierWatcher', info.interfaces[0], register)
owner = own()
installation = Path('installation.json')
installation.write_text('{"version":"1.2.3"}')
listener.write_text('http://127.0.0.1:39210/setup\n')
calls.write_text('')
tray = subprocess.Popen(['gjs', 'tray'], stderr=subprocess.PIPE, text=True)
try:
    wait(lambda: len(registrations) == 1)
    first, path = registrations[0]
    props, = call(first, path, 'org.freedesktop.DBus.Properties', 'GetAll', GLib.Variant('(s)', (SNI,)))
    assert props['Id'] == props['IconName'] == 'decklab' and props['Menu'] == '/MenuBar' and props['ItemIsMenu']
    wait(lambda: layout()[2][2])
    rows = layout()
    assert len(rows) == 5 and not rows[0][2]
    assert rows[0][1].startswith('DeckLab 1.2.3 '), rows
    assert rows[1][1] == ('完成首次设置' if zh else 'Finish Setup'), rows
    subprocess.run(['gjs', 'tray'], check=True, timeout=3)
    assert calls.read_text() == ''
    click(1)
    wait(lambda: calls.read_text() == 'open\n')
    clipboard = Gtk.Clipboard.get(Gdk.SELECTION_CLIPBOARD)
    click(2)
    wait(lambda: clipboard.wait_for_text() == 'http://127.0.0.1:39210/setup')
    # Setup also completes without the Web listener changing. Opening the
    # same menu should discover that transition, without polling in idle.
    override = Path('override')
    override.write_text('http://127.0.0.1:39210/\n')
    call(TRAY, '/MenuBar', MENU, 'AboutToShow', GLib.Variant('(i)', (0,)))
    wait(lambda: layout()[1][1] == ('打开工作台' if zh else 'Open Workbench'))
    override.unlink()
    # A restart can change both the bind address and the setup state.
    installation.write_text('{"version":"1.2.4"}')
    listener.write_text('http://[::1]:42980/\n')
    click(2)
    wait(lambda: clipboard.wait_for_text() == 'http://[::1]:42980/')
    assert layout()[1][1] == ('打开工作台' if zh else 'Open Workbench')
    assert layout()[0][1].startswith('DeckLab 1.2.4 '), layout()
    # A refresh can invalidate a copy while the original lookup is returning.
    # Keep the old clipboard if the replacement listener isn't available.
    override.write_text('http://127.0.0.1:4321/\n')
    hold = Path('hold')
    in_flight = Path('in-flight')
    in_flight.unlink(missing_ok=True)
    hold.touch()
    click(2)
    wait(in_flight.exists)
    listener.unlink()
    override.unlink()
    click(3)
    hold.unlink()
    wait(lambda: not layout()[2][2])
    assert clipboard.wait_for_text() == 'http://[::1]:42980/'
    # Change the response without notifying the file monitor. A click while
    # the old menu is still enabled must perform a new lookup and reject it.
    for url in ('https://example.test/', 'http://127.0.0.1:90000/', 'http://127.0.0.1:1234/?query',
                'http://127.0.0.1:4321/\nhttp://127.0.0.1:4321/'):
        override.write_text('http://127.0.0.1:4321/\n')
        click(3)
        wait(lambda: layout()[2][2])
        override.write_text(url + '\n')
        click(2)
        wait(lambda: not layout()[2][2])
        assert clipboard.wait_for_text() == 'http://[::1]:42980/'
    override.unlink()
    assert len(registrations) == 1
    Gio.bus_unown_name(owner)
    owner = own()
    wait(lambda: len(registrations) == 2)
    assert registrations[1] == registrations[0] and not layout()[2][2]
    listener.write_text('http://127.0.0.1:39000/\n')
    installation.write_text('incomplete')
    call(TRAY, '/MenuBar', MENU, 'AboutToShow', GLib.Variant('(i)', (0,)))
    wait(lambda: layout()[2][2])
    assert layout()[0][1].startswith('DeckLab · '), layout()
    click(4)
    assert tray.wait(timeout=3) == 0 and calls.read_text() == 'open\n'
finally:
    if tray.poll() is None:
        tray.terminate()
    _, stderr = tray.communicate(timeout=3)
    assert not stderr, stderr
