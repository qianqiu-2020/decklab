/* The existing device heading and menu are shared with discovery and translation. */
(function (browser: Window) {
  'use strict';

  interface View {key: string; serial?: string; connectionId?: string}
  interface Board {key: string; serial?: string; connection_id?: string; label: string; attachment_label?: string; alive?: boolean}
  interface Options {
    current(): View | null;
    isCurrent(view: View): boolean;
    board(key: string): Board | undefined;
    adopt(view: View, key: string, serial?: string, connectionId?: string): void;
    select(key: string): void;
    refreshDevices(): void;
  }
  interface Receipt {
    ok?: boolean; error?: string; label?: string; attachment_label?: string; device_key?: string;
    serial?: string; old_serial?: string; connection_id?: string; recovered?: boolean; note?: string; hint?: string;
  }
  const {byId, fetch} = browser.DeckLabUI;
  const translate = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;
  const describe = (error: unknown) => error instanceof Error ? error.message : String(error);
  const changed = '设备连接已变化，请重新选择设备';

  function bind(options: Options) {
    const name = byId('d-name'), status = byId('d-status'), hint = byId('d-hint');
    const reconnect = byId('b-rescue') as HTMLButtonElement;
    const pending = new Set<string>();

    function snapshot(action: 'label' | 'switch-mode' | 'rescue') {
      const view = options.current();
      if (!view || !options.isCurrent(view)) return;
      const {key, serial, connectionId} = view;
      const lock = JSON.stringify([action, key, serial, connectionId]);
      if (pending.has(lock)) return;
      const matches = () => {
        const board = options.board(key);
        return options.isCurrent(view) && view.key === key && view.serial === serial && view.connectionId === connectionId
          && !!board && board.serial === serial && board.connection_id === connectionId && (action !== 'switch-mode' || board.alive);
      };
      if (!matches()) { status.textContent = changed; return; }
      return {view, key, serial, connectionId, lock, matches};
    }

    async function post(route: string, payload: object): Promise<Receipt> {
      const response = await fetch(route, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
      return response.json();
    }

    name.addEventListener('click', async () => {
      // A confirmed archive may be renamed even while its board is offline.
      const target = snapshot('label');
      if (!target) return;
      const {view, key, serial, connectionId, lock} = target;
      const question = serial ? '修改设备标签（日志目录仍为设备序列号）'
        : '修改串口标签（1–64 位字母、数字、点、下划线或连字符，不改变设备身份）';
      const label = browser.prompt(translate(question), name.textContent || '');
      if (!label || !target.matches()) return;
      pending.add(lock);
      try {
        const result = await post('/api/label', {key, serial, connection_id:connectionId, label});
        if (!target.matches()) return;
        if (!result.ok) { status.textContent = ' 改名失败：' + (result.error || ''); return; }
        if (!serial && !result.serial && result.label) {
          const board = options.board(key);
          if (!board) return;
          name.textContent = board.label = result.label;
          board.attachment_label = result.attachment_label || result.label;
        } else {
          const nextKey = result.device_key || result.label;
          if (nextKey) options.adopt(view, nextKey, result.serial);
        }
        options.refreshDevices();
      } catch (error) {
        if (target.matches()) status.textContent = ' 改名失败：' + describe(error);
      } finally {
        pending.delete(lock);
      }
    });

    byId('b-switch').addEventListener('click', async () => {
      const target = snapshot('switch-mode');
      if (!target?.serial) return;
      const {view, key, serial, connectionId, lock} = target;
      const question = translate('确认换板？当前板卡的串口和刷机关联将解除。');
      if (!browser.confirm(question + '\n' + name.textContent + ' · SN ' + serial) || !target.matches()) return;
      pending.add(lock);
      status.textContent = ' 正在解除串口和刷机关联…';
      const waiting = status.firstChild;
      try {
        const result = await post('/api/switch-mode', {key, serial, connection_id:connectionId, actor:'web'});
        if (!options.isCurrent(view)) return;
        if (!result.ok || !result.device_key) {
          if (target.matches()) status.textContent = ' 进入换板模式失败：' + (result.error || '');
          return;
        }
        if (result.old_serial && result.old_serial !== serial) {
          status.textContent = changed;
          options.refreshDevices();
          return;
        }
        const replacement = options.board(result.device_key);
        if (replacement?.alive && !replacement.serial && result.connection_id && replacement.connection_id === result.connection_id
            && (target.matches() || !options.board(key)?.alive)) {
          // Discovery may already show the old archive and the new pending attachment.
          options.select(replacement.key);
        } else if (target.matches() && !replacement?.alive) {
          options.adopt(view, result.device_key, '', result.connection_id);
        } else {
          options.refreshDevices();
          return;
        }
        if (options.current()?.key === result.device_key) {
          status.textContent = ' 串口和刷机关联已解除。接好新板后可绑定控制槽位，或启动到登录提示后自动识别';
        }
        options.refreshDevices();
      } catch (error) {
        if (target.matches()) status.textContent = ' 进入换板模式失败：' + describe(error);
      } finally {
        pending.delete(lock);
        if (options.isCurrent(view) && status.firstChild === waiting) status.textContent = changed;
      }
    });

    reconnect.addEventListener('click', async () => {
      // A present adapter can need recovery before the collector has an open file descriptor.
      const target = snapshot('rescue');
      if (!target) return;
      const {view, key, serial, connectionId, lock} = target;
      pending.add(lock);
      reconnect.disabled = true;
      status.textContent = ' 正在重新连接串口（USB 软拔插）…';
      const waiting = status.firstChild;
      try {
        const result = await post('/api/rescue', {key, serial, connection_id:connectionId, mode:'rebind'});
        if (!target.matches()) return;
        const detail = result.note || result.error;
        status.textContent = ' ' + (result.recovered ? '采集已恢复' : result.ok ? '步骤完成，尚未确认采集恢复' : '自愈失败')
          + (detail ? '：' + detail : '');
        hint.hidden = !result.hint;
        if (result.hint) hint.textContent = result.hint;
        options.refreshDevices();
      } catch (error) {
        if (target.matches()) status.textContent = ' 自愈请求失败：' + describe(error);
      } finally {
        pending.delete(lock);
        if (options.isCurrent(view)) {
          reconnect.disabled = false;
          if (status.firstChild === waiting) status.textContent = changed;
        }
      }
    });
  }
  Object.assign(browser, {DeckLabBoardActions:{bind}});
})(window);
