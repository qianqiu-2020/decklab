import type {FlashImageArtifact} from './image-inputs';
import type {FlashWorkspaceFlow} from './workspace';
import type {FastbootDirectory} from '../../image-store/model';

/* Edit station presets and hand execution over to the existing task observer. */
export const {mountFastbootSequence} = (function (browser: Window) {
  'use strict';
  const {h, render, Fragment} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  const english = () => browser.DeckLabI18n?.locale === 'en';
  const endpoint = '/api/flash-target';
  type Task = FlashTaskReceipt;
  type Files = Record<string, string>;
  interface Preset {id: string; revision: string; name: string; script: string; files?: Files}
  interface Example {id: string; name: string; description: string; script: string; files: string[]}
  interface SequenceList {presets: Preset[]; examples?: Example[]}
  interface Options {
    host: HTMLDetailsElement;
    request<T extends object>(url: string, payload?: object): Promise<T>;
    view(): {board: FlashBoard | null; flow: FlashWorkspaceFlow; sequence: number; busy: boolean;
      canManage: boolean; supported: boolean; canPrepare: boolean};
    prepareTarget(preserveBootROM: boolean): Promise<boolean>;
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
    let presets: Preset[] = [], examples: Example[] = [], exampleId = '';
    let selected: Preset | null = null, name = '', script = '';
    let note: import('preact').ComponentChildren = '';
    let files: Files = {}, replaceName = '', working = false, uploading = false, openedFromDownloads = false;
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
      files = {...selected?.files};
      note = '';
      draw();
    }

    function currentPreset() {
      return presets.find(item => item.id === selected?.id);
    }

    function presetChanged() {
      return !!selected && currentPreset()?.revision !== selected.revision;
    }

    function stagesPayload() {
      return script.split('\n').some(line => /^(?:fastboot\s+)?(?:stage|download)\s/.test(line.trim()));
    }

    function draftChanged(preset: Preset) {
      const original = preset.files || {};
      return name !== preset.name || script !== preset.script || Object.keys(original).length !== Object.keys(files).length
        || Object.entries(files).some(([file, id]) => original[file] !== id);
    }

    function chooseFiles(replacement = '', directory = false) {
      const input = host.querySelector<HTMLInputElement>('#fl-sequence-files-input');
      if (!input || input.disabled) return;
      replaceName = replacement;
      input.multiple = !replacement;
      input.toggleAttribute('webkitdirectory', directory);
      input.click();
    }

    function draw() {
      const {board, flow, busy, canManage, supported, canPrepare} = options.view();
      host.hidden = flow !== 'normal' || !canManage;
      if (host.hidden) return;
      const canRun = supported && !!board?.target_id && !!board.target_generation;
      const reference = requestFor(board?.target_id), disabled = busy || working || uploading;
      const fileDisabled = disabled || !board;
      const dirty = !!selected && draftChanged(selected);
      const changed = presetChanged();
      const example = examples.find(item => item.id === exampleId);
      render(h(Fragment, null,
        h('summary', null, '自定义 Fastboot'),
        examples.length ? h('section', {class:'fl-details', key:'examples', 'aria-labelledby':'fl-sequence-examples-title'},
          h('strong', {id:'fl-sequence-examples-title'}, '内置诊断示例'),
          h('div', {class:'ft-actions'},
            h('select', {id:'fl-sequence-example', 'aria-labelledby':'fl-sequence-examples-title', value:exampleId, disabled,
              onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
                exampleId = event.currentTarget.value;
                draw();
              }}, h('option', {value:''}, '选择示例'),
              examples.map(item => h('option', {key:item.id, value:item.id}, item.name))),
            h('button', {id:'fl-sequence-copy-example', type:'button', disabled:disabled || !example, onClick:copyExample}, '复制到命令序列')),
          example ? h(Fragment, null, h('p', {class:'fl-hint'}, example.description),
            h('pre', {'data-i18n-ignore':''}, example.script)) : null) : null,
        stagesPayload() && (board?.mode === 'loader' || board?.mode === 'bootrom') &&
          h('p', {id:'fl-sequence-stage', class:'fl-hint'}, board.mode === 'bootrom'
            ? '当前是 BootROM。若序列需要这个阶段，请直接准备或运行序列。读取板载身份或磁盘会启动临时加载器。'
            : '当前是下载加载器。若序列需要 BootROM，请先重新进入下载模式。'),
        h('div', {class:'fl-sequence-header'},
          h('label', {class:'ft-field'}, '命令序列', h('select', {id:'fl-sequence-picker', 'data-i18n-ignore':'', value:selected?.id || '', disabled,
            onChange:(ev: import('preact').TargetedEvent<HTMLSelectElement>) => select(ev.currentTarget.value)},
          h('option', {value:''}, english() ? 'New' : '新建'),
          changed && !currentPreset() && h('option', {value:selected?.id}, selected?.name),
          presets.map(item => h('option', {key:item.id, value:item.id}, item.name)))),
          h('button', {id:'fl-sequence-refresh', type:'button', disabled, onClick:load}, '刷新序列'),
          h('label', {class:'ft-field'}, english() ? 'Name' : '名称', h('input', {type:'text', value:name, maxLength:120, disabled,
            onInput:(ev: import('preact').TargetedEvent<HTMLInputElement>) => { name = ev.currentTarget.value; draw(); }}))),
        h('div', {class:'fl-sequence-workspace'},
          h('section', {class:'fl-sequence-files', 'aria-labelledby':'fl-sequence-files-title'},
            h('div', {class:'fl-sequence-files-head'},
              h('strong', {id:'fl-sequence-files-title'}, '序列文件'),
              uploading ? h('button', {type:'button', onClick:() => options.cancelUpload()}, '取消上传')
                : h('div', {class:'fl-sequence-file-actions'},
                  h('button', {id:'fl-sequence-add-file', type:'button', disabled:fileDisabled, onClick:() => chooseFiles()}, '添加文件'),
                  h('button', {type:'button', disabled:fileDisabled, onClick:() => chooseFiles('', true)}, '添加目录')),
              h('input', {id:'fl-sequence-files-input', type:'file', hidden:true, disabled:fileDisabled,
                onChange:(ev: import('preact').TargetedEvent<HTMLInputElement>) => {
                  const chosen = Array.from(ev.currentTarget.files || []), replacement = replaceName;
                  ev.currentTarget.value = '';
                  if (chosen.length) void addFiles(chosen, replacement);
                }})),
            h('ul', null, Object.keys(files).sort().map(file => h('li', {key:file},
              h('code', {'data-i18n-ignore':''}, file),
              h('div', {class:'fl-sequence-file-actions'},
                h('button', {type:'button', disabled, onClick:() => {
                  script = [script.trimEnd(), 'fastboot stage ' + (file.includes(' ') ? '"' + file + '"' : file)]
                    .filter(Boolean).join('\n');
                  draw();
                }}, '插入 stage'),
                h('button', {type:'button', disabled:fileDisabled, onClick:() => chooseFiles(file)}, english() ? 'Replace' : '替换'),
                h('button', {type:'button', disabled, onClick:() => { delete files[file]; draw(); }}, english() ? 'Remove' : '移除'))))),
            h('p', {class:'fl-hint'}, '先上传文件，再在 stage 行填写文件名。替换文件会保留这个名字。')),
          h('label', {class:'ft-field'}, '每行一个步骤', h('textarea', {id:'fl-sequence-script', rows:7, spellcheck:false,
            value:script, disabled, placeholder:'fastboot stage u-boot.itb\nfastboot continue',
            onInput:(ev: import('preact').TargetedEvent<HTMLTextAreaElement>) => { script = ev.currentTarget.value; draw(); }}))),
        h('details', {class:'fl-details', key:'syntax'},
          h('summary', null, '命令示例'),
          h('pre', null, 'fastboot stage u-boot.itb\nfastboot continue'),
          h('p', {class:'fl-hint'}, '换接下载设备时，可用 wait-usb 产品号 阶段 秒数 等待同一块板重新出现，阶段写 bootrom、spl 或 uboot。')),
        h('div', {class:'fl-sequence-footer'},
          h('button', {type:'button', disabled:disabled || changed || !name.trim() || !script.trim(), onClick:() => edit(false)}, '保存序列'),
          h('button', {type:'button', disabled:disabled || changed || !selected, onClick:() => edit(true)}, '删除序列'),
          h('button', {id:'fl-sequence-run', type:'button', class:'pri',
            disabled:disabled || !reference && (!(canRun || canPrepare) || !selected || dirty || changed), onClick:run},
            reference ? '查询原任务' : canPrepare ? '准备设备' : '运行序列'),
          reference && board?.target_id && missing.has(board.target_id) ? h('button', {type:'button', disabled,
            onClick:() => {
              if (browser.confirm(tr('确认原请求未创建后台任务，再清除查询状态。'))) { remember(board.target_id!, ''); note = ''; draw(); }
            }}, '清除查询状态') : null),
        changed && h('div', {class:'ft-actions'},
          h('span', {role:'status'}, '此序列已在工位修改或删除。'),
          h('button', {id:'fl-sequence-load-revision', type:'button', disabled,
            onClick:() => select(currentPreset()?.id || '')}, currentPreset() ? '载入工位版本' : '清空已删除序列')),
        !canRun && !canPrepare ? h('p', {class:'fl-hint'}, '连接并核实支持自定义 Fastboot 的刷机 USB 后可运行序列。') : null,
        h('p', {class:'log-note', role:'status'}, note)), host);
    }

    function errorText(error: unknown) { return error instanceof Error ? error.message : String(error); }

    async function load() {
      if (working || options.view().busy) return;
      working = true;
      draw();
      try {
        const response = await options.request<SequenceList>(endpoint, {action:'sequence-list'});
        presets = response.presets;
        examples = response.examples || [];
        note = '';
      } catch (error) { note = errorText(error); }
      finally { working = false; draw(); }
    }

    async function open(directory: FastbootDirectory) {
      const {board, flow, sequence, busy, canManage} = options.view();
      if (!canManage || busy || working || uploading || flow !== 'normal')
        throw new Error(tr('当前设备或任务状态已变化，请重新选择。'));
      if (selected ? draftChanged(selected) : !!(name.trim() || script.trim() || Object.keys(files).length)) {
        if (!browser.confirm(tr('当前序列有未保存的改动，确定打开其他序列？')))
          throw new Error(tr('仍在编辑当前序列。'));
      }
      const response = await options.request<SequenceList>(endpoint, {action:'sequence-list'});
      const current = options.view();
      if (!current.canManage || current.busy || current.flow !== 'normal' || current.sequence !== sequence
          || (board && !options.current(board, sequence)))
        throw new Error(tr('当前设备或任务状态已变化，请重新选择。'));
      const preset = response.presets.find(item => item.id === directory.id && item.revision === directory.revision);
      if (!preset) throw new Error(tr('序列已修改，请刷新已下载后重新选择。'));
      presets = response.presets;
      examples = response.examples || [];
      select(preset.id);
      openedFromDownloads = !host.open;
      host.open = true;
    }

    async function copyExample() {
      if (!exampleId || working || uploading || options.view().busy) return;
      if (selected ? draftChanged(selected) : !!(name.trim() || script.trim() || Object.keys(files).length)) {
        if (!browser.confirm(tr('当前序列有未保存的改动，确定打开其他序列？'))) return;
      }
      working = true;
      draw();
      try {
        const {preset} = await options.request<{preset:Preset}>(endpoint, {action:'sequence-save', example_id:exampleId});
        presets = [...presets.filter(item => item.id !== preset.id), preset];
        select(preset.id);
        note = '命令序列已保存';
      } catch (error) { note = errorText(error); }
      finally { working = false; draw(); }
    }

    async function edit(remove: boolean) {
      if (working || options.view().busy || presetChanged()) return;
      const previous = selected;
      if (remove && (!previous || !browser.confirm(tr('删除命令序列 ') + previous.name + (english() ? '?' : '？')))) return;
      working = true;
      draw();
      try {
        const identity = previous && {id:previous.id, revision:previous.revision};
        const response = await options.request<{preset?:Preset}>(endpoint, remove
          ? {action:'sequence-delete', ...identity} : {action:'sequence-save', ...identity, name, script, files});
        presets = presets.filter(item => item.id !== previous?.id);
        if (response.preset) presets.push(response.preset);
        select(response.preset?.id || '');
        note = remove ? '命令序列已删除' : '命令序列已保存';
      } catch (error) { note = errorText(error); }
      finally { working = false; draw(); }
    }

    async function addFiles(chosen: File[], replacement: string) {
      if (uploading || working || options.view().busy) return;
      const {board, sequence} = options.view();
      if (!board) return;
      uploading = true;
      draw();
      try {
        for (const file of chosen) {
          if (!options.current(board, sequence)) break;
          const relative = file.webkitRelativePath?.split('/').slice(1).join('/');
          const alias = replacement || relative || file.name;
          if (!replacement && Object.keys(files).length >= 100) {
            note = '每条命令序列最多保留 100 个文件。';
            break;
          }
          if (!replacement && Object.prototype.hasOwnProperty.call(files, alias)) {
            note = h(Fragment, null, '已有同名文件，请在文件列表中选择替换。 ', h('span', {'data-i18n-ignore':''}, alias));
            break;
          }
          let received = false;
          await options.upload(file, artifact => {
            files = {...files, [alias]:artifact.id};
            received = true;
            note = '';
          });
          if (!received) break;
        }
      } catch (error) { note = errorText(error); }
      finally { uploading = false; draw(); }
    }

    async function run() {
      const {board, flow, sequence, busy, canManage, supported, canPrepare} = options.view(), target = board?.target_id;
      if (!canManage || busy || working || uploading || flow !== 'normal') return;
      const original = requestFor(target), preset = selected;
      if (!original && (!preset || presetChanged() || draftChanged(preset))) return;
      if (canPrepare && !original) {
        working = true;
        note = '';
        draw();
        // An identity helper would take an attached BootROM out of the stage
        // where a staged diagnostic expects to run.
        try { await options.prepareTarget(stagesPayload()); }
        finally { working = false; draw(); }
        return;
      }
      if ((!supported && !original) || !board || !target || !board.target_generation) return;
      const stage = board.mode === 'bootrom' ? 'BootROM' : board.mode === 'loader' ? tr('下载加载器') : '';
      const identity = [board.label, board.serial && 'SN ' + board.serial, options.port(board), stage].filter(Boolean).join(' · ');
      if (!original && !browser.confirm(identity + '\n' + name + '\n\n' + script)) return;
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

    host.addEventListener('toggle', () => {
      const refresh = host.open && !host.hidden && !openedFromDownloads;
      openedFromDownloads = false;
      if (refresh) void load();
    });
    return {draw, open};
  }
  return {mountFastbootSequence};
})(window);
