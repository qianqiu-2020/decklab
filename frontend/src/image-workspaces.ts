// Owner-only host file inspection. Edited bytes become a new reviewed image.
const deckLabImageWorkspaces = (function (browser: Window) {
  'use strict';
  type FileEntry = deckLabImageDocument.FileEntry
  type HostDirectory = deckLabImageSources.Directory;
  type ImageArtifact = import('./browser-modules/flashing/evidence/image-inputs').FlashImageArtifact;
  type ImagePreparationJob = import('./browser-modules/flashing/evidence/image-preparation').FlashImagePreparationJob;
  interface WorkspaceTask extends ImagePreparationJob {id: string; request_id?: string}
  interface WorkspaceResult {artifact?: ImageArtifact; task?: WorkspaceTask; preparation_task?: WorkspaceTask}
  interface EditableWorkspace {directory: string; revision: string; files?: FileEntry[]; editable: boolean}
  type WorkspaceChange = {action: 'fork'} | {action: 'save'; path: string; text: string}
    | {action: 'replace'; path: string; replacement_id: string};
  interface PendingRequest {signature: string; id: string}
  interface WorkspaceClient {
    request<T>(path: string, payload: object): Promise<T>;
    watch(task: WorkspaceTask, scope: {key: string}, update: (task: WorkspaceTask) => void): Promise<WorkspaceResult>;
  }
  interface WorkspaceOptions {
    byId(id: string): HTMLElement;
    fetch: typeof fetch;
    formatBytes(bytes: number): string;
    copyText(value: string): unknown;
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
  const global = browser as Window & {
    DeckLabImageWorkspaces: {create: typeof create};
    DeckLabTasks: {createClient(fetch: typeof browser.fetch): WorkspaceClient};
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
    const client = global.DeckLabTasks.createClient(options.fetch);
    const dialog = $('image-workspace-dialog') as HTMLDialogElement;
    // The same asset also runs with markup from an installed Web component.
    dialog.textContent = '';
    let artifact: ImageArtifact | null = null;
    let choose: ((item: ImageArtifact) => void) | null = null;
    let files: FileEntry[] = [], directory: HostDirectory | null = null;
    let member = '', revision = '', generation = 0, readRevision = 0, browseRevision = 0;
    let filePreview: deckLabImageDocument.Preview | null = null;
    let feedback = '', cancellingTask = '';
    let busy = false, reading = false, archiveOnly = false;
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
        h('details', {id:'iw-location', class:'iw-location'},
          h('summary', null, '控制机路径'),
          h('label', {class:'ft-field'}, h('input', {id:'iw-directory', type:'text', spellcheck:false,
            'aria-label':'控制机路径', placeholder:archiveOnly ? '镜像包的绝对路径' : '镜像包或解压目录的绝对路径',
            disabled:busy, onKeyDown:(event) => {
              if (event.key !== 'Enter' || event.isComposing || event.keyCode === 229 || busy) return;
              event.preventDefault();
              const path = directoryInput.value.trim();
              if (!artifact && /\.(tar\.gz|tgz|tar|zip)$/i.test(path)) void importPath(path);
              else void browse();
            }})),
          h('div', {class:'fl-source-actions'},
            h('button', {id:'iw-browse', type:'button', disabled:busy, onClick:browse}, '浏览控制机'),
            h('button', {id:'iw-copy', type:'button', onClick:() => options.copyText(directoryInput.value)}, '复制路径'),
            h('button', {id:'iw-import', type:'button', hidden:!!artifact, disabled:busy,
              onClick:() => importPath(directoryInput.value.trim())}, '导入路径')),
          h('p', {id:'iw-import-hint', class:'log-note', hidden:!!artifact || !archiveOnly}, '内存启动请选择原始镜像包。'),
          h('div', {id:'iw-directories', class:'iw-directories', hidden:!directory},
            directory && h(deckLabImageSources.DirectoryBrowser, {result:directory, busy,
              canChooseDirectory:!artifact && !archiveOnly, showArchives:!artifact, formatBytes:options.formatBytes,
              browse:(path: string) => { directoryInput.value = path; void browse(); }, choose:importPath}))),
        h('div', {id:'iw-status-row', class:'iw-status-row'},
          h('p', {id:'iw-status', role:'status'}, feedback),
          h('button', {id:'iw-cancel', type:'button', hidden:!activeTask, disabled:cancelling, onClick:cancelTask},
            cancelling ? '正在取消…' : '取消准备')),
        h(deckLabImageDocument.DocumentView, {files, member, preview:filePreview, visible:!!artifact, busy, reading,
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
    async function browse() {
      if (busy || !dialog.open) return;
      const seq = generation, visit = ++browseRevision, value = directoryInput.value.trim();
      const current = () => seq === generation && visit === browseRevision && dialog.open && directoryInput.value.trim() === value;
      status('正在读取目录…');
      try {
        const result = await client.request<HostDirectory>(endpoint, {action:'directories', directory:value});
        if (!current()) return;
        directoryInput.value = result.directory; directory = result;
        status('');
      } catch (error) {
        if (current()) status(message(error));
      }
    }
    async function load() {
      if (!artifact) return;
      const seq = ++generation;
      busy = true; controls();
      try {
        const result = await client.request<EditableWorkspace>(endpoint, {action:'list', id:artifact.id});
        if (seq !== generation) return;
        revision = result.revision; directoryInput.value = result.directory;
        resetPreview(); files = result.files || [];
        status(result.editable ? '修改后请重新读取此目录，生成新的镜像预览。' : '覆盖文件会创建可编辑副本，保留原镜像缓存。');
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
      const ext = (file.name.split('.').pop() || '').toLowerCase(), textual = textFormats.includes(ext);
      filePreview = {file, mode:textual ? 'loading' : 'binary'};
      reading = textual; controls();
      if (!textual) return;
      try {
        const result = await client.request<{text: string}>(endpoint,
          {action:'read', id:artifact.id, path:file.name, revision});
        if (!current()) return;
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
        if (current()) { filePreview = {file, mode:'failed'}; status(message(error)); }
      } finally {
        if (current()) { reading = false; controls(); }
      }
    }
    async function use(result: WorkspaceResult, keepOpen = false, waiting = '正在准备镜像目录…') {
      if (result.task) {
        activeTask = result.task; status(waiting);
        try {
          result = await client.watch(result.task, {key:''}, task => {
            activeTask = task;
            const {phase, done = 0, total} = task.progress || {};
            status((phase && (phases[phase] || phase) || waiting) +
              (total ? ' · ' + options.formatBytes(done) + ' / ' + options.formatBytes(total) : ''));
          });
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
        const result = await deckLabWorkspaceRequests.editImage<WorkspaceResult>(client, endpoint, request);
        await use(result, change.action === 'fork');
        pendingEdit = null;
      } catch (error) {
        if (deckLabWorkspaceRequests.isDefinitiveFailure(error)) pendingEdit = null;
        status(message(error));
      } finally {
        busy = false; controls();
      }
    }
    async function importPath(path: string) {
      if (busy) return;
      if (!path) { status('请选择镜像包或输入控制机路径。'); return; }
      const data = {action:archiveOnly ? 'import-archive' : 'import', path};
      const signature = JSON.stringify(data);
      if (pendingImport?.signature !== signature) pendingImport = {signature, id:requestKey('image-import-')};
      ++generation;
      busy = true; controls(); status('正在导入镜像…');
      try {
        const request = {...data, request_id:pendingImport.id};
        const result = await deckLabWorkspaceRequests.importImage<WorkspaceResult>(client, endpoint, request);
        await use(result, false, '正在导入镜像…');
        pendingImport = null;
      } catch (error) {
        if (deckLabWorkspaceRequests.isDefinitiveFailure(error)) pendingImport = null;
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
      if (busy) return;
      artifact = selected || null; choose = onChoose || null; archiveOnly = !!settings?.archiveOnly;
      ++generation; files = []; revision = ''; directory = null; resetPreview();
      location.open = !artifact;
      directoryInput.value = ''; status(''); dialog.showModal();
      if (artifact) load(); else browse();
    }
    return {open};
  }
  const registered = {create};
  Object.assign(global, {DeckLabImageWorkspaces:registered});
  return registered;
})(window);
