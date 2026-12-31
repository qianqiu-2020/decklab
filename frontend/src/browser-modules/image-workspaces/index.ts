// Edited bytes become a new image revision for review.
import type {FlashImageArtifact as ImageArtifact} from '../flashing/evidence/image-inputs';
import type {FlashImagePreparationJob as ImagePreparationJob} from '../flashing/evidence/image-preparation';
import {createClient, taskError} from '../tasks/client';
import {DirectoryBrowser, type Directory as HostDirectory} from './controller-sources';
import {DocumentView, type FileEntry, type Preview} from './document-view';
import {editImage, importImage, isDefinitiveFailure} from './workspace-requests';


interface WorkspaceTask extends ImagePreparationJob {id: string; request_id?: string; result?: WorkspaceResult}
interface WorkspaceResult extends NonNullable<ImagePreparationJob['result']> {
  artifact?: ImageArtifact;
  task?: WorkspaceTask;
  preparation_task?: WorkspaceTask;
}
interface EditableWorkspace {directory: string; revision: string; files?: FileEntry[]; editable: boolean}
type WorkspaceChange = {action: 'fork'} | {action: 'save'; path: string; text: string}
  | {action: 'replace'; path: string; replacement_id: string};
interface PendingRequest {signature: string; id: string}
interface WorkspaceOptions {
  byId(id: string): HTMLElement;
  fetch: typeof fetch;
  formatBytes(bytes: number): string;
  copyText(value: string): unknown;
  canBrowseHost?(): boolean;
  uploadFromBrowser?(): void;
}
interface Editor {
  textInput: {getElement(): HTMLElement};
  session: {on(event: 'change', callback: () => void): void; setMode(mode: string): void};
  getValue(): string;
  setValue(text: string, cursor: number): void;
  setTheme(theme: string): void;
  setReadOnly(value: boolean): void;
  clearSelection(): void;
  resize(): void;
}
const browser: Window = window;
const global = browser as Window & {
  ace?: {edit(container: HTMLElement, options: object): Editor};
};
const {h, render, Fragment} = global.preact;
const phases: Record<string, string> = {'copying-image-directory':'创建可编辑副本', 'importing-image':'正在导入镜像'};
const endpoint = '/api/image-workspace';
const textFormats = ['json', 'yaml', 'yml', 'txt', 'cfg', 'conf', 'md'];

function message(error: unknown) {
  return error && typeof error === 'object' && 'message' in error && typeof error.message === 'string'
    ? error.message : String(error);
}
function requestKey(prefix: string) {
  return prefix + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2);
}
function create(options: WorkspaceOptions) {
  const $ = options.byId;
  const client = createClient(options.fetch);
  const dialog = $('image-workspace-dialog') as HTMLDialogElement;
  dialog.textContent = '';
  let selectedPath: string | null = null;
  let artifact: ImageArtifact | null = null;
  let choose: ((item: ImageArtifact) => void) | null = null;
  let files: FileEntry[] = [], directory: HostDirectory | null = null;
  let member = '', revision = '', generation = 0, readRevision = 0, browseRevision = 0;
  let filePreview: Preview | null = null;
  let feedback = '', cancellingTask = '';
  let busy = false, reading = false, archiveOnly = false, editInPlace = false;
  let activeTask: WorkspaceTask | null = null;
  let pendingEdit: PendingRequest | null = null, pendingImport: PendingRequest | null = null;
  let codeEditor: Editor | null = null, editorLoad: Promise<Editor | null> | null = null;

  function status(value: string) {
    feedback = value;
    controls();
  }

  function WorkspaceDialog() {
    const cancelling = !!activeTask && activeTask.id === cancellingTask;
    return h(Fragment, null,
      h('header', null,
        h('div', null, h('h2', {id:'iw-title'}, artifact ? '镜像工作目录' : '从控制机导入镜像'),
          h('p', {id:'iw-image-name', class:'log-note', 'data-i18n-ignore':''}, artifact?.name || '')),
        h('button', {id:'iw-close', type:'button', disabled:busy, onClick:() => {
          if (!busy) dialog.close();
        }}, '关闭')),
      h('details', {id:'iw-location', class:'iw-location', hidden:options.canBrowseHost?.() === false},
        h('summary', null, '控制机路径'),
        h('label', {class:'ft-field'}, h('input', {id:'iw-directory', type:'text', spellcheck:false,
          'aria-label':'控制机路径', placeholder:archiveOnly ? '镜像包的绝对路径' : '镜像包或解压目录的绝对路径',
          disabled:busy, onInput:() => { selectedPath = null; }, onKeyDown:(event) => {
            if (event.key !== 'Enter' || event.isComposing || event.keyCode === 229 || busy) return;
            event.preventDefault();
            const path = controllerPath();
            if (!artifact && /\.(tar\.gz|tgz|tar|zip)$/i.test(path)) void importPath(path);
            else void browse();
          }})),
        h('div', {class:'fl-source-actions'},
          h('button', {id:'iw-browse', type:'button', disabled:busy, onClick:browse}, '浏览控制机'),
          h('button', {id:'iw-copy', type:'button', onClick:() => options.copyText(controllerPath())}, '复制路径'),
          h('button', {id:'iw-import', type:'button', hidden:!!artifact, disabled:busy,
            onClick:() => importPath(controllerPath())}, '导入路径')),
        h('div', {id:'iw-import-hint', class:'log-note', hidden:!!artifact},
          h('span', null, archiveOnly ? '内存启动直接读取原始镜像包，请保留原文件。'
            : '导入镜像包时直接读取原文件。使用期间请勿移动、修改或删除原文件。'),
          h('span', null, '只能浏览 DeckLab 服务可读的目录。文件在浏览器所在电脑上时，可直接上传。'),
          options.uploadFromBrowser && h('button', {id:'iw-browser-upload', type:'button', disabled:busy,
            onClick:() => {
              if (busy || artifact || options.canBrowseHost?.() === false) return;
              dialog.close();
              options.uploadFromBrowser?.();
            }}, '上传镜像文件')),
        h('div', {id:'iw-directories', class:'iw-directories', hidden:!directory},
          directory && h(DirectoryBrowser, {result:directory, busy,
            canChooseDirectory:!artifact && !archiveOnly, showArchives:!artifact, formatBytes:options.formatBytes,
            browse:(path: string) => { setControllerPath(path); void browse(); }, choose:importPath}))),
      h('div', {id:'iw-status-row', class:'iw-status-row'},
        h('p', {id:'iw-status', role:'status'}, feedback),
        h('button', {id:'iw-cancel', type:'button', hidden:!activeTask, disabled:cancelling, onClick:cancelTask},
          cancelling ? '正在取消…' : '取消准备')),
      h(DocumentView, {files, member, preview:filePreview, visible:!!artifact, busy, reading, editInPlace,
        formatBytes:options.formatBytes, refresh:load, select:selectFile, save:saveText,
        chooseReplacement:() => fileInput.click(), replace}),
      h('div', {class:'iw-footer'}, h('button', {id:'iw-fork', type:'button', disabled:busy, hidden:!artifact, onClick:fork},
        '创建可编辑副本')));
  }

  function controls() {
    render(h(WorkspaceDialog, null), dialog);
    codeEditor?.setReadOnly(busy || reading);
  }
  controls();
  const location = $('iw-location') as HTMLDetailsElement;
  const directoryInput = $('iw-directory') as HTMLInputElement;
  const fileInput = $('iw-upload') as HTMLInputElement;
  const textInput = $('iw-text') as HTMLTextAreaElement;
  const editorHost = $('iw-code');
  function editor() {
    if (!editorLoad) {
      function script(name: string) {
        return new Promise<void>((resolve, reject) => {
          const node = document.createElement('script');
          node.src = '/vendor/ace/' + name;
          node.onload = () => resolve();
          node.onerror = reject;
          document.head.appendChild(node);
        });
      }
      editorLoad = script('ace.js').then(() =>
        Promise.all(['mode-json.js', 'mode-yaml.js', 'theme-github.js', 'theme-tomorrow_night.js'].map(script))
      ).then(() => {
        const instance = global.ace?.edit(editorHost, {fontSize:13, showPrintMargin:false, tabSize:2,
          useWorker:false, wrap:true}) || null;
        if (!instance) return null;
        codeEditor = instance;
        instance.textInput.getElement().setAttribute('aria-label', global.DeckLabI18n?.translate('文件内容') || '文件内容');
        instance.session.on('change', () => { textInput.value = instance.getValue(); });
        return instance;
      }).catch(() => null);
    }
    return editorLoad;
  }
  function resetPreview() {
    filePreview = null;
    ++readRevision; member = ''; reading = false;
  }
  function setControllerPath(path: string) {
    directoryInput.value = path;
    // A single-line input strips CR and LF. Keep a selected path intact until edited.
    selectedPath = directoryInput.value === path ? null : path;
  }
  function controllerPath() {
    return selectedPath ?? directoryInput.value;
  }
  async function browse() {
    if (busy || !dialog.open || options.canBrowseHost?.() === false) return;
    const seq = generation, visit = ++browseRevision, value = controllerPath();
    const current = () => seq === generation && visit === browseRevision && dialog.open && controllerPath() === value;
    status('正在读取目录…');
    try {
      const result = await client.request<HostDirectory>(endpoint, {action:'directories', directory:value});
      if (!current()) return;
      setControllerPath(result.directory); directory = result;
      status('');
    } catch (error) {
      if (current()) { directory = null; status(message(error)); }
    }
  }
  async function load() {
    if (!artifact) return;
    const seq = ++generation;
    busy = true; controls();
    try {
      const result = await client.request<EditableWorkspace>(endpoint, {action:'list', id:artifact.id});
      if (seq !== generation) return;
      revision = result.revision; setControllerPath(result.directory);
      resetPreview(); files = result.files || [];
      editInPlace = result.editable;
      status(editInPlace ? '保存或替换会直接修改当前目录。要保留原文件，请先创建可编辑副本。' : '保存或替换会自动创建副本，保留原镜像。');
    } catch (error) {
      if (seq === generation) status(message(error));
    } finally {
      if (seq === generation) { busy = false; controls(); }
    }
  }
  async function selectFile(file: FileEntry) {
    if (busy || !artifact) return;
    const seq = generation, selected = ++readRevision;
    const current = () => seq === generation && selected === readRevision && dialog.open;
    member = file.name;
    textInput.value = '';
    const name = file.name.slice(file.name.lastIndexOf('/') + 1);
    const dot = name.lastIndexOf('.');
    const ext = dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
    const mode = ext && !textFormats.includes(ext) ? 'binary' : file.size > 1024 * 1024 ? 'large' : 'loading';
    if (filePreview?.mode === 'failed') feedback = '';
    filePreview = {file, mode};
    reading = mode === 'loading'; controls();
    if (!reading) return;
    try {
      const result = await client.request<{text: string}>(endpoint,
        {action:'read', id:artifact.id, path:file.name, revision});
      if (!current()) return;
      // Older collectors may return UTF-8 containing binary control bytes.
      if (typeof result.text !== 'string' || /[\x00-\x08\x0b\x0e-\x1f\x7f]/.test(result.text)) {
        filePreview = {file, mode:'binary'};
        return;
      }
      textInput.value = result.text;
      const native = await editor();
      if (!current()) return;
      if (native) {
        native.setTheme('ace/theme/' + (global.matchMedia?.('(prefers-color-scheme: dark)').matches
          ? 'tomorrow_night' : 'github'));
        native.session.setMode('ace/mode/' + (ext === 'json' ? 'json' : ['yaml', 'yml'].includes(ext) ? 'yaml' : 'text'));
        native.setValue(result.text, -1); native.clearSelection();
      }
      filePreview = {file, mode:native ? 'ace' : 'text'};
      controls();
      native?.resize();
    } catch (error) {
      if (!current()) return;
      const code = taskError(error).status;
      if (code === 415 || code === 413) filePreview = {file, mode:code === 415 ? 'binary' : 'large'};
      else { filePreview = {file, mode:'failed'}; feedback = message(error); }
    } finally {
      if (current()) { reading = false; controls(); }
    }
  }
  async function use(result: WorkspaceResult, keepOpen = false, waiting = '正在准备镜像目录…') {
    if (result.task) {
      activeTask = result.task; status(waiting);
      try {
        result = await client.watchResult<WorkspaceTask, WorkspaceResult>(result.task, {key:''}, task => {
          activeTask = task;
          const {phase, done = 0, total} = task.progress || {};
          status((phase && (phases[phase] || phase) || waiting) +
            (total ? ' · ' + options.formatBytes(done) + ' / ' + options.formatBytes(total) : ''));
        }) || {};
      } finally { activeTask = null; cancellingTask = ''; controls(); }
    }
    if (!result.artifact?.id || !result.artifact.name) throw new Error('镜像尚未准备好');
    const next = {...result.artifact, preparation_task:result.preparation_task};
    choose?.(next);
    artifact = next;
    if (keepOpen) await load();
    else dialog.close();
  }
  function saveText() {
    if (busy || reading || !member || !filePreview || !['ace', 'text'].includes(filePreview.mode)) return;
    void edit({action:'save', path:member, text:textInput.value});
  }
  async function edit(change: WorkspaceChange) {
    if (busy || !artifact || !revision) return;
    busy = true; controls();
    try {
      const data = {...change, id:artifact.id, revision};
      const signature = JSON.stringify(data);
      if (pendingEdit?.signature !== signature) pendingEdit = {signature, id:requestKey('image-edit-')};
      const request = {...data, request_id:pendingEdit.id};
      const result = await editImage<WorkspaceResult>(client, endpoint, request);
      await use(result, change.action === 'fork');
      pendingEdit = null;
    } catch (error) {
      if (isDefinitiveFailure(error)) pendingEdit = null;
      status(message(error));
    } finally {
      busy = false; controls();
    }
  }
  async function importPath(path: string) {
    if (busy || options.canBrowseHost?.() === false) return;
    if (!path) { status('请选择镜像包或输入控制机路径。'); return; }
    const data = {action:archiveOnly ? 'import-archive' : 'import', path} as const;
    const signature = JSON.stringify(data);
    if (pendingImport?.signature !== signature) pendingImport = {signature, id:requestKey('image-import-')};
    ++generation;
    busy = true; controls(); status('正在导入镜像…');
    try {
      const request = {...data, request_id:pendingImport.id};
      const result = await importImage<WorkspaceResult>(client, endpoint, request);
      await use(result, false, '正在导入镜像…');
      pendingImport = null;
    } catch (error) {
      if (isDefinitiveFailure(error)) pendingImport = null;
      status(message(error));
    } finally { busy = false; controls(); }
  }
  function fork() { void edit({action:'fork'}); }
  async function replace() {
    const file = fileInput.files?.[0];
    if (!file || busy || !member || !revision) return;
    busy = true; controls();
    try {
      const {artifact: staged} = await client.request<{artifact: ImageArtifact}>(endpoint, {action:'stage', name:file.name, size:file.size});
      for (let offset = 0; offset < file.size;) {
        const bytes = new Uint8Array(await file.slice(offset, offset + 1024 * 1024).arrayBuffer());
        let raw = '';
        for (const byte of bytes) raw += String.fromCharCode(byte);
        await client.request('/api/artifact-append', {id:staged.id, offset, data_b64:btoa(raw)});
        offset += bytes.length;
        status('上传替换文件 · ' + options.formatBytes(offset) + ' / ' + options.formatBytes(file.size));
      }
      await client.request('/api/artifact-seal', {id:staged.id});
      busy = false; await edit({action:'replace', path:member, replacement_id:staged.id});
    } catch (error) { status(message(error)); }
    finally { busy = false; fileInput.value = ''; controls(); }
  }
  async function cancelTask() {
    const task = activeTask, seq = generation;
    if (!task || cancellingTask === task.id) return;
    cancellingTask = task.id;
    controls();
    try { await client.request('/api/task-cancel', {id:task.id}); }
    catch (error) {
      if (seq === generation && activeTask?.id === task.id) {
        cancellingTask = '';
        status(message(error));
      }
    }
  }
  dialog.addEventListener('cancel', event => { if (busy) event.preventDefault(); });
  dialog.addEventListener('close', () => { if (!dialog.open) ++generation; });

  function open(selected?: ImageArtifact | null, onChoose?: (item: ImageArtifact) => void, settings?: {archiveOnly?: boolean}) {
    if (busy || !selected && options.canBrowseHost?.() === false) return;
    artifact = selected || null; choose = onChoose || null; archiveOnly = !!settings?.archiveOnly;
    ++generation; files = []; revision = ''; directory = null; editInPlace = false; resetPreview();
    location.open = !artifact;
    setControllerPath(''); status(''); dialog.showModal();
    if (artifact) load(); else browse();
  }
  return {open};
}

export const imageWorkspaces = {create};
