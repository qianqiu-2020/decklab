import type {Board} from './model';
import {deviceChannels} from '../extension-channels/model';

// Snapshot for display only. The collector still checks the exact connection,
// current owners and running work at admission.
export function boardAvailability(board: Board) {
  const owners = board.channel_owners ?? {};
  const input = board.input_owner;
  const whole = input?.scope === 'board' ? input : null;
  const keyboard = board.serial_input_owner || (!input?.scope ? input : null);
  const serial = owners.serial?.[0] || (input?.scope === 'channel' && input.channel === 'serial' ? input : null);
  const counts = board.session_counts;
  const activity = board.task_activity;
  const desktop = board.desktop_activity;
  const transfer = board.transfer_activity;
  const serialTransfer = transfer?.channel === 'serial' || (!transfer && !!counts?.transfer);
  const known = counts != null && typeof board.task_busy === 'boolean' && !board.registry_degraded;
  const busy = !!(board.task_busy || board.busy || board.operation);
  // Older collectors cannot distinguish a scoped command from exclusive work.
  const exclusive = activity?.exclusive ?? busy;
  const sharing = !!(busy || desktop || transfer || board.session_active || (counts && Object.values(counts).some(n => n > 0))
    || keyboard || serial || owners.ssh?.length || owners.adb?.length);
  const extensions = deviceChannels(board);
  // Changed probes may still be held against another attachment. Never
  // ascribe those holds to this board; use its own extension_blocks below.
  const active = extensions.filter(channel => channel.sessions?.length && channel.state !== 'changed');
  // A station-only channel can block a built-in path without revealing its
  // driver's label or owner. Keep that separate from a whole-board hold.
  const blocked = board.extension_blocks ?? [];
  const blocksBoard = blocked.includes('board') || active.some(channel => channel.board_policy === 'respect');
  const channelRecovery = extensions.some(channel => channel.state === 'recovery');
  const writing = known && board.alive && !board.capture_paused && !board.identity_error && !board.serial_conflict;
  const recovery = activity?.recovery || whole?.state === 'recovery' || serial?.state === 'recovery'
    || owners.ssh?.some(l => l.state === 'recovery') || owners.adb?.some(l => l.state === 'recovery');
  const occupied = whole ? whole.state === 'recovery' ? '待恢复' : '已预约' :
    exclusive ? activity?.recovery ? '待恢复' : '任务占用' : '';
  const state = occupied || (sharing || blocksBoard ? '通路使用中' : writing ? '可预约' : '待核实');
  const managed = !!board.serial || board.management_mode === 'port' && !!(active.length || blocked.length);
  const badge = !managed || board.registry_degraded ? '' : recovery || channelRecovery ? '待恢复' :
    occupied || (serial || keyboard || serialTransfer ? '串口占用' : desktop?.mode === 'control' ? '桌面控制' :
      sharing || active.length || blocked.length ? '通路使用中' : '');
  return {owners, whole, keyboard, serial, counts, busy, sharing, writing, occupied, state, badge, known, desktop, transfer, serialTransfer,
    extensions, active, blocksBoard, blocked, recovery, paths:activity?.paths ?? {}};
}
