import {createDialogView} from './view';
import type {Board, Boot, Picker, Result, Side} from './view';

export function createBootComparison(host: HTMLDialogElement, preact: typeof import('preact'), fetcher: typeof fetch) {
  const {h, render} = preact;
  const Dialog = createDialogView(preact);
  const sides: Side[] = ['left', 'right'];
  const picker = (device = ''): Picker => ({device, boot:'', options:[]});
  const ready = '选择两次启动后比较。';
  let devices: Board[] = [];
  let picks = {left:picker(), right:picker()};
  const bootRequests: Partial<Record<Side, AbortController>> = {};
  let compareRequest: AbortController | undefined;
  let status = ready, comparing = false, result: Result | undefined;
  let mounted = false;

  function paint() {
    render(h(Dialog, {devices, picks, status, comparing, result, selectDevice, selectBoot,
      compare:() => { void compare(); }, close:() => host.close()}), host);
  }

  async function request<T>(path: string, parameters: Record<string, string>, errorText: string, signal: AbortSignal): Promise<T> {
    const reply = await fetcher(path + '?' + new URLSearchParams(parameters), {cache:'no-store', signal});
    const result = await reply.json() as T & {error?: string};
    if (!reply.ok) throw new Error(result.error || errorText);
    return result;
  }

  function resetComparison() {
    compareRequest?.abort();
    compareRequest = undefined;
    comparing = false;
    result = undefined;
    status = ready;
  }

  function invalidateRequests() {
    for (const side of sides) {
      bootRequests[side]?.abort();
      delete bootRequests[side];
    }
    resetComparison();
  }

  async function fetchBoots(side: Side) {
    bootRequests[side]?.abort();
    const device = devices.find(board => board.key === picks[side].device);
    if (!device) return;
    const pending = new AbortController();
    bootRequests[side] = pending;
    const current = () => host.open && bootRequests[side] === pending;
    try {
      const {boots = []} = await request<{boots?: Boot[]}>('/api/logs', {key:device.key, serial:device.serial}, '读取归档失败', pending.signal);
      if (!current()) return;
      picks[side] = {device:device.key, options:boots, boot:boots[side === 'left' && boots.length > 1 ? 1 : 0]?.id || ''};
      if (!comparing) status = boots.length ? ready : '该设备暂无可识别的启动记录。';
    } catch (error) {
      if (!current()) return;
      status = error instanceof Error ? error.message : '读取归档失败';
    }
    delete bootRequests[side];
    paint();
  }

  function selectDevice(side: Side, key: string) {
    picks[side] = picker(key);
    resetComparison();
    paint();
    void fetchBoots(side);
  }

  function selectBoot(side: Side, id: string) {
    picks[side].boot = id;
    resetComparison();
    paint();
  }

  async function compare() {
    if (comparing) return;
    const left = devices.find(board => board.key === picks.left.device);
    const right = devices.find(board => board.key === picks.right.device);
    const leftId = picks.left.boot, rightId = picks.right.boot;
    if (!left || !right || !leftId || !rightId) {
      status = '请先选择两次启动。'; paint(); return;
    }
    if (left.serial === right.serial && leftId === rightId) {
      status = '请选择不同的启动记录。'; paint(); return;
    }
    const pending = new AbortController();
    compareRequest = pending;
    const current = () => host.open && compareRequest === pending;
    comparing = true;
    status = '正在比较…';
    result = undefined;
    paint();
    try {
      const compared = await request<Result>('/api/boot-compare', {left_key:left.key, left_serial:left.serial, left_id:leftId,
        right_key:right.key, right_serial:right.serial, right_id:rightId}, '比较失败', pending.signal);
      if (!current()) return;
      if (!compared.counts || !Array.isArray(compared.clues) || !Array.isArray(compared.rows)) throw new Error('比较失败');
      result = compared;
      status = '对比完成。只显示变化处及前后两行。';
    } catch (error) {
      if (!current()) return;
      status = error instanceof Error ? error.message : '比较失败';
    }
    compareRequest = undefined;
    comparing = false;
    paint();
  }

  function open(selected: Pick<Board, 'key'> | undefined, available: (Omit<Board, 'serial'> & {serial?: string})[] = []) {
    devices = available.filter((board): board is Board => !!board.serial);
    if (!devices.length) return;
    invalidateRequests();
    const key = devices.find(board => board.key === selected?.key)?.key || devices[0].key;
    picks = {left:picker(key), right:picker(key)};
    if (!mounted) {
      // Existing Web packages serve the same dialog shell with static children.
      while (host.firstChild) host.removeChild(host.firstChild);
      host.addEventListener('close', () => {
        if (host.open) return;
        invalidateRequests();
        render(null, host);
      });
      mounted = true;
    }
    paint();
    if (!host.open) host.showModal();
    sides.forEach(side => { void fetchBoots(side); });
  }

  return {open};
}
