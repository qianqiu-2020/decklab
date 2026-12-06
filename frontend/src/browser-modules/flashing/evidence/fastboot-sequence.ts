import type {FlashImageArtifact} from './image-inputs';
import type {FlashWorkspaceFlow} from './workspace';

/* Edit station presets and hand execution over to the existing task observer. */
export const {mountFastbootSequence} = (function (browser: Window) {
  'use strict';
  const {h, render, Fragment} = browser.preact;
  const endpoint = '/api/flash-target';
  type Task = FlashTaskReceipt;
  interface Preset {id: string; revision: string; name: string; script: string}
  interface Options {
    host: HTMLDetailsElement;
    request<T extends object>(url: string, payload?: object): Promise<T>;
    view(): {board: FlashBoard | null; flow: FlashWorkspaceFlow; sequence: number; busy: boolean; supported: boolean};
    current(board: FlashBoard, sequence: number): boolean;
    observe(task: Task, board: FlashBoard, sequence: number): void;
    scope(board: FlashBoard): object;
    port(board: FlashBoard): string;
    requestId(): string;
    clientId?: string;
    upload(file: File, consume: (artifact: FlashImageArtifact) => void): Promise<void>;
    cancelUpload(): boolean;
  }

  function mountFastbootSequence(options: Options) {
    const host = options.host;
    let presets: Preset[] = [], selected: Preset | null = null, name = '', script = '', note = '';
    let working = false, uploading = false;
    const storage = (target: string) => 'decklab-fastboot-sequence:' + target;
    const pending = new Map<string, string>();
    const missing = new Set<string>();

    function remember(target: string, id: string) {
      if (id) pending.set(target, id);
      else { pending.delete(target); missing.delete(target); }
      try {
        if (id) browser.sessionStorage.setItem(storage(target), id);
        else browser.sessionStorage.removeItem(storage(target));
      } catch (_) { /* In-memory references still prevent a second submission. */ }
    }

    function requestFor(target?: string) {
      if (!target) return '';
      let id = pending.get(target);
      try { id ||= browser.sessionStorage.getItem(storage(target)) || ''; } catch (_) { /* Restricted browser storage. */ }
      return id || '';
    }

    function select(id: string) {
      selected = presets.find(item => item.id === id) || null;
      name = selected?.name || '';
      script = selected?.script || '';
      note = '';
      draw();
    }

    function currentPreset() {
      return presets.find(item => item.id === selected?.id);
    }

    function presetChanged() {
      return !!selected && currentPreset()?.revision !== selected.revision;
    }

    function draw() {
      const {board, flow, busy, supported} = options.view();
      host.hidden = flow !== 'normal' || !board?.target_id || !supported;
      if (host.hidden) return;
      const reference = requestFor(board?.target_id), disabled = busy || working;
      const dirty = !!selected && (name !== selected.name || script !== selected.script);
      const changed = presetChanged();
      render(h(Fragment, null,
        h('summary', null, '自定义 Fastboot'),
        h('div', {class:'ft-actions'},
          h('label', {class:'ft-field'}, '命令序列', h('select', {id:'fl-sequence-picker', value:selected?.id || '', disabled,
            onChange:(ev: import('preact').TargetedEvent<HTMLSelectElement>) => select(ev.currentTarget.value)},
          h('option', {value:''}, '新建'),
          changed && !currentPreset() && h('option', {value:selected?.id}, selected?.name),
          presets.map(item => h('option', {key:item.id, value:item.id}, item.name)))),
          h('button', {id:'fl-sequence-refresh', type:'button', disabled, onClick:load}, '刷新序列'),
          h('label', {class:'ft-field'}, '名称', h('input', {type:'text', value:name, maxLength:120, disabled,
            onInput:(ev: import('preact').TargetedEvent<HTMLInputElement>) => { name = ev.currentTarget.value; draw(); }}))),
        h('label', {class:'ft-field'}, '每行一个步骤', h('textarea', {id:'fl-sequence-script', rows:6, spellcheck:false, value:script, disabled,
          placeholder:'getvar:version-IC\ngetvar:version-bootloader',
          onInput:(ev: import('preact').TargetedEvent<HTMLTextAreaElement>) => { script = ev.currentTarget.value; draw(); }})),
        h('div', {class:'ft-actions'},
          h('label', {class:'ft-field'}, '添加下载文件', h('input', {type:'file', disabled,
            onChange:(ev: import('preact').TargetedEvent<HTMLInputElement>) => {
              const file = ev.currentTarget.files?.[0];
              ev.currentTarget.value = '';
              if (file) void addFile(file);
            }})),
          uploading ? h('button', {type:'button', onClick:() => options.cancelUpload()}, '取消上传') : null,
          h('button', {type:'button', disabled:disabled || changed || !name.trim() || !script.trim(), onClick:() => edit(false)}, '保存序列'),
          h('button', {type:'button', disabled:disabled || changed || !selected, onClick:() => edit(true)}, '删除序列'),
          h('button', {id:'fl-sequence-run', type:'button', class:'pri', disabled:disabled || !reference && (!selected || dirty || changed), onClick:run},
            reference ? '查询原任务' : '运行序列'),
          reference && board?.target_id && missing.has(board.target_id) ? h('button', {type:'button', disabled,
            onClick:() => {
              if (browser.confirm('确认原请求未创建后台任务，再清除查询状态。')) { remember(board.target_id!, ''); note = ''; draw(); }
            }}, '清除查询状态') : null),
        h('p', {class:'fl-hint'}, '换接下载设备时，可用 wait-usb 产品号 芯片 秒数 等待同一端口。'),
        changed && h('div', {class:'ft-actions'},
          h('span', {role:'status'}, '此序列已在工位修改或删除。'),
          h('button', {id:'fl-sequence-load-revision', type:'button', disabled,
            onClick:() => select(currentPreset()?.id || '')}, currentPreset() ? '载入工位版本' : '清空已删除序列')),
        h('p', {class:'log-note', role:'status'}, note)), host);
    }

    function errorText(error: unknown) { return error instanceof Error ? error.message : String(error); }

    async function load() {
      if (working || options.view().busy) return;
      working = true;
      draw();
      try {
        const response = await options.request<{presets:Preset[]}>(endpoint, {action:'sequence-list'});
        presets = response.presets;
        note = '';
      } catch (error) { note = errorText(error); }
      finally { working = false; draw(); }
    }

    async function edit(remove: boolean) {
      if (working || options.view().busy || presetChanged()) return;
      const previous = selected;
      if (remove && (!previous || !browser.confirm('删除命令序列 ' + previous.name + '？'))) return;
      working = true;
      draw();
      try {
        const identity = previous && {id:previous.id, revision:previous.revision};
        const response = await options.request<{preset?:Preset}>(endpoint, remove
          ? {action:'sequence-delete', ...identity} : {action:'sequence-save', ...identity, name, script});
        presets = presets.filter(item => item.id !== previous?.id);
        if (response.preset) presets.push(response.preset);
        select(response.preset?.id || '');
        note = remove ? '命令序列已删除' : '命令序列已保存';
      } catch (error) { note = errorText(error); }
      finally { working = false; draw(); }
    }

    async function addFile(file: File) {
      uploading = true;
      try {
        await options.upload(file, artifact => {
          script = (script.trimEnd() ? script.trimEnd() + '\n' : '') + 'download ' + artifact.id;
          note = artifact.name + ' · ' + artifact.id;
        });
      } finally { uploading = false; draw(); }
    }

    async function run() {
      const {board, flow, sequence, busy, supported} = options.view(), target = board?.target_id;
      if (busy || working || !supported || flow !== 'normal' || !board || !target || !board.target_generation) return;
      const original = requestFor(target), preset = selected;
      if (!original) {
        if (!preset || presetChanged() || name !== preset.name || script !== preset.script ||
            !browser.confirm(options.port(board) + '\n' + name + '\n\n' + script)) return;
      }
      const generation = board.target_generation, id = original || options.requestId();
      const isCurrent = () => options.current(board, sequence) && board.target_generation === generation;
      remember(target, id);
      working = true;
      note = original ? '正在查询原任务…' : '正在提交命令序列…';
      draw();
      try {
        const {task} = original ? await options.request<{task:Task}>(
          '/api/task?request_id=' + encodeURIComponent(id) + '&target_id=' + encodeURIComponent(target))
          : await options.request<{task:Task}>(endpoint, {...options.scope(board), action:'sequence-run',
            id:preset!.id, revision:preset!.revision, client_id:options.clientId || '', request_id:id});
        if (!task?.id || task.flash?.operation !== 'fastboot-sequence') throw new Error('任务响应与原命令序列不匹配');
        remember(target, '');
        if (isCurrent()) { note = ''; options.observe(task, board, sequence); }
      } catch (error) {
        const status = (error as {status?:number}).status;
        if (original && status === 404) missing.add(target);
        if (!original && status && status < 500 && status !== 408) remember(target, '');
        if (isCurrent()) note = errorText(error) + (requestFor(target) ? ' · 请按原请求查询，避免重复执行。' : '');
      } finally { working = false; draw(); }
    }

    host.addEventListener('toggle', () => { if (host.open && !host.hidden) void load(); });
    return {draw};
  }
  return {mountFastbootSequence};
})(window);
