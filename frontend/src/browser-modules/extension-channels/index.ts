import type {Board} from '../device-directory/model';
import {createChannelClient, type Command} from './client';
import {canBind} from './forms';
import {matchesDevice} from './model';
import {renderDialog, type View} from './view';

export function mountExtensionChannels(browser: Window, pollDevices: () => void) {
  const ui = browser.DeckLabUI;
  const button = ui.byId('b-extension-channels');
  const dialog = ui.byId('extension-channels-dialog') as HTMLDialogElement;
  let client: ReturnType<typeof createChannelClient>;
  let authorized = false, configured = false;
  let boards: Board[] = [];
  let active: View | undefined;

  const visible = () => authorized && configured;
  const current = (view: View) => visible() && view === active && dialog.open;
  function dismiss() {
    active = undefined;
    if (dialog.open) dialog.close();
    browser.preact.render(null, dialog);
  }
  function updateAccess() {
    button.hidden = !visible();
    if (visible()) client ??= createChannelClient(browser);
    if (button.hidden && active) dismiss();
  }

  // A station dialog can stay open across a disconnect. Do not take an
  // action on a new attachment just because its name did not change.
  function targetChanged(view: View, command: Command) {
    if (command.action === 'recover' || command.action === 'close') return false;
    if (command.action === 'bind') {
      if (command.serial === '') return false;
      return !boards.some(b => {
        if (!canBind(b) || (b.alive ? b.connection_id : undefined) !== command.connection_id) return false;
        return b.management_mode === 'port' ? !command.serial : b.serial === command.serial;
      });
    }
    const channel = view.inventory?.channels.find(c => c.id === view.selected);
    if (!channel || channel.binding === 'standalone') return !channel;
    if (channel.connection_id) return !boards.some(b => b.alive && matchesDevice(channel, b));
    return boards.some(b => b.alive && matchesDevice(channel, b));
  }
  function devices(rows: Board[], enabled = false) {
    boards = rows;
    configured = enabled;
    updateAccess();
    const board = active?.board;
    if (board && !rows.some(b => b.key === board.key && b.serial === board.serial && b.alive === board.alive &&
        b.connection_id === board.connection_id && b.management_mode === board.management_mode)) {
      dismiss();
    }
  }

  function draw(view: View) {
    if (!current(view)) return;
    renderDialog(dialog, view, boards, {
      refresh:() => void refresh(view),
      pick:id => {
        if (!current(view) || view.progress || id === view.selected) return;
        view.selected = id;
        view.receipt = undefined;
        view.operation = '';
        if (client.pending.has(id) || view.error) void refresh(view);
        else draw(view);
      },
      select:id => { view.operation = id; draw(view); },
      send:command => {
        if (view.error || !current(view) || view.progress) return;
        if (targetChanged(view, command)) {
          view.error = '通路连接已变化，请核对设备后重新检测。';
          draw(view);
          return;
        }
        void refresh(view, command);
      },
      check:() => void refresh(view),
      acknowledge:() => {
        if (!current(view) || view.progress || view.receipt?.state !== 'unknown') return;
        if (!browser.confirm(uiText('已核实原操作的结果？仅清除本页提醒，不会重发动作。'))) return;
        client.acknowledge(view.selected, view.receipt.request_id);
        view.receipt = undefined;
        void refresh(view);
      }
    });
  }
  const uiText = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;

  async function refresh(view: View, command?: Command) {
    if (!current(view) || view.progress) return;
    const id = view.selected;
    const checking = client.pending.has(id);
    const existing = view.inventory?.channels.find(c => c.id === id);
    view.error = '';
    try {
      if (command || checking) {
        view.progress = checking ? '正在查询原请求…' : '正在执行通路操作…';
        draw(view);
        const receipt = await client.request(id, command);
        if (!current(view)) return;
        view.receipt = receipt;
        // Reading the result of a driver call must not launch another
        // physical probe, especially while a command is still in flight.
        if (receipt.state === 'running' || receipt.state === 'unknown') return;
        if (existing && receipt.state === 'completed' && command) {
          if (command.action === 'call') return;
          if (command.action === 'renew' && receipt.expires) {
            const session = existing.sessions?.find(s => s.session_id === command.session_id);
            if (session) {
              session.expires = receipt.expires;
              return;
            }
          }
        }
        pollDevices();
      }
      view.progress = '正在检测扩展通路…';
      draw(view);
      // Never infer a new target from a device name or a different probe.
      // Device launch is pinned even if the owner changes the binding.
      const inventory = await client.list(view.board ? id : undefined, view.board?.serial || undefined,
        view.board?.alive ? view.board.connection_id : undefined);
      if (!current(view)) return;
      if (view.board && !inventory.channels.some(c =>
        c.id === id && c.display === 'device' && matchesDevice(c, view.board!))) {
        view.inventory = undefined;
        if (command?.action === 'bind' && view.receipt?.state === 'completed') return;
        view.error = '设备或通路绑定已变化，请从设备列表重新打开。';
        return;
      }
      view.inventory = inventory;
      if (!id) view.selected = inventory.channels[0]?.id || '';
    } catch (error) {
      view.inventory = undefined;
      view.error = error instanceof Error ? error.message : '无法检测扩展通路';
    } finally {
      if (current(view)) {
        view.progress = '';
        draw(view);
        const receipt = view.receipt;
        if (receipt && (receipt.state === 'completed' || receipt.state === 'failed')) {
          client.acknowledge(id, receipt.request_id);
        }
      }
    }
  }
  function open(board?: Board, id?: string) {
    if (!visible() || dialog.open) return;
    const selected = id ?? client.pending.keys().next().value ?? '';
    active = {board:board && {...board}, selected, progress:'', error:'', operation:''};
    dialog.showModal();
    void refresh(active);
    dialog.querySelector<HTMLButtonElement>('.board-tests-head button:last-child')?.focus();
  }
  dialog.addEventListener('close', () => { if (!dialog.open) dismiss(); });
  button.addEventListener('click', () => open());
  button.hidden = true;
  return {
    access(value: boolean) { authorized = value; updateAccess(); },
    devices, visible, openBoard:open, openStation:() => open(),
    leaveBoard() { if (active?.board) dismiss(); }
  };
}
