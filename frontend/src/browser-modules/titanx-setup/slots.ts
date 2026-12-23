import type {Inventory} from '../control-slots/model';
import {rackBoards, type RackLayout} from '../control-slots/station-plan';
import type {Candidate} from './station';

export type SlotOrder = 'board' | 'controller' | 'layer' | 'usb';
export type Position = {key:string; number?:number; slot:number; layer?:number};

// A saved port name can outlive the controller that used to occupy it.
// A layer is a hint from the local drawing, never a hardware identity.
export function positions(inventory: Inventory, layout: RackLayout) {
  const result = new Map<string, Position>();
  const bindings = inventory.serial_bindings || [], controllers = inventory.serial_controllers || [];
  const bays = rackBoards(layout).filter(bay => bay.board !== 'empty');
  for (const {serial, controller_key:key, controller_current, slot} of bindings) {
    if (controller_current !== true || !key || !Number.isInteger(slot) || slot < 0 || slot > 3 ||
        !serial || serial.startsWith('@port:') || bindings.filter(item => item.serial === serial).length !== 1 ||
        bindings.filter(item => item.controller_key === key && item.slot === slot).length !== 1) continue;
    const matches = controllers.filter(item => item.key === key);
    if (matches.length !== 1 || !matches[0].connection_id || !matches[0].slots.includes(slot)) continue;
    const number = matches[0].number;
    result.set(serial, {key, slot, number:number && Number.isInteger(number) && number > 0 ? number : undefined,
      layer:bays.find(bay => bay.slot === slot)?.layer});
  }
  return result;
}

// The server already returns a stable board order. Keep unmatched boards at
// the end in that order and compare numeric USB segments (e.g. 2 before 10).
export function ordered(boards: Candidate[], order: SlotOrder) {
  if (order === 'board') return boards;
  return [...boards].sort((left, right) => {
    if (order === 'usb') {
      const a = left.usb_path, b = right.usb_path;
      return a && b ? a.localeCompare(b, 'en', {numeric:true}) : Number(!!b) - Number(!!a);
    }
    const a = left.position, b = right.position;
    if (!a || !b) return Number(!!b) - Number(!!a);
    if (order === 'layer' && (!a.layer || !b.layer)) return Number(!!b.layer) - Number(!!a.layer);
    return (a.number ?? Infinity) - (b.number ?? Infinity) || a.key.localeCompare(b.key, 'en', {numeric:true}) ||
      (order === 'layer' ? (a.layer || 0) - (b.layer || 0) : a.slot - b.slot);
  });
}

// Toggling a checkbox must not silently renumber other boards. Only an
// explicit sort starts a fresh sequence from one.
export function selectBoards(boards: Candidate[], previous = new Map<string, string>()) {
  const slots = new Map(previous), used = new Set(slots.values());
  let next = 1;
  for (const {serial} of boards) {
    if (slots.has(serial)) continue;
    while (used.has(String(next))) next++;
    slots.set(serial, String(next++));
  }
  return slots;
}

export function validSlot(value: string) {
  return /^[1-9][0-9]{0,4}$/.test(value) && Number(value) <= 65535;
}

export function assignments(boards: Candidate[], picks: Map<string, string>) {
  const slots: Record<number, string> = {};
  if (!picks.size) return null;
  for (const {serial} of boards) {
    if (!picks.has(serial)) continue;
    const slot = picks.get(serial) || '';
    if (!validSlot(slot) || slots[Number(slot)]) return null;
    slots[Number(slot)] = serial;
  }
  return Object.keys(slots).length === picks.size ? slots : null;
}
