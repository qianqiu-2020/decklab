// Owner-only host file inspection. Edited bytes become a new reviewed image.
const deckLabImageWorkspaces = (function (browser: Window) {
  'use strict';
  interface FileEntry {name: string; size: number}
  interface HostEntry {name: string; path: string; size?: number}
  interface HostDirectory {
    directory: string;
    parent: string;
    directories?: HostEntry[];
    archives?: HostEntry[];
    files?: FileEntry[];
  }
  interface ImageArtifact {id: string; name?: string; preparation_task?: WorkspaceTask}
  interface WorkspaceTask {id: string; progress?: {phase?: string; done?: number; total?: number}}
  interface WorkspaceResult {artifact?: ImageArtifact; task?: WorkspaceTask; preparation_task?: WorkspaceTask}
  interface EditableWorkspace {directory: string; revision: string; files?: FileEntry[]; editable: boolean}
  interface FilePreview {file: FileEntry; mode: 'loading' | 'binary' | 'ace' | 'text' | 'failed'}
  interface ImageFileRequest {
    action: 'list' | 'read' | 'save' | 'replace';
    id?: string;
    path: string;
    revision: string;
    text?: string;
    replacement_id?: string;
    request_id?: string;
  }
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
  const phases: Record<string, string> = {'copying-image-directory':'创建可编辑副本', 'importing-image':'正在导入镜像包'};
  const endpoint = '/api/image-workspace';
  const textFormats = ['json', 'yaml', 'yml', 'txt', 'cfg', 'conf', 'md'];

  function message(error: unknown) {
    return error && typeof error === 'object' && 'message' in error && typeof error.message === 'string'
      ? error.message : String(error);
  }
  function finalError(error: unknown) {
    return error && typeof error === 'object' && (('permanent' in error && error.permanent) || ('result' in error && error.result));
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
    let filePreview: FilePreview | null = null;
    let feedback = '', cancellingTask = '';
    let busy = false, reading = false, archiveOnly = false;
    let activeTask: WorkspaceTask | null = null;
    let pendingEdit: PendingRequest | null = null, pendingImport: PendingRequest | null = null;
    let codeEditor: Editor | null = null, editorLoad: Promise<Editor | null> | null = null;

    function WorkspaceFile({file}: {file: FileEntry}) {
      return h('button', {type:'button', class:'iw-file-row', 'data-i18n-ignore':'',
        title:file.name, disabled:busy, 'aria-pressed':String(file.name === member),
        onClick:() => { if (!busy) selectFile(file); }},
        h('span', null, file.name.split('/').pop()), h('small', null, options.formatBytes(file.size)));
    }
    function WorkspaceFiles() {
      const folders = new Map<string, {name: string; files: FileEntry[]}>();
      const ordered: (FileEntry | {name: string; files: FileEntry[]})[] = [];
      files.forEach(file => {
        const parent = file.name.slice(0, Math.max(0, file.name.lastIndexOf('/')));
        if (!parent) { ordered.push(file); return; }
        let folder = folders.get(parent);
        if (!folder) {
          folder = {name:parent, files:[]};
          folders.set(parent, folder);
          ordered.push(folder);
        }
        folder.files.push(file);
      });
      return h(Fragment, null, ordered.map(entry => 'files' in entry ?
        h('details', {key:'folder:' + entry.name, class:'iw-folder', open:true},
          h('summary', {'data-i18n-ignore':''}, entry.name + '/'),
          entry.files.map(file => h(WorkspaceFile, {key:file.name, file}))) :
        h(WorkspaceFile, {key:entry.name, file:entry})));
    }
    function HostDirectoryRow({item, folder, canChooseDirectory}: {
      item: HostEntry; folder: boolean; canChooseDirectory: boolean
    }) {
      return h('div', {class:'iw-source-row'},
        h('button', {type:'button', class:'iw-directory-row ' + (folder ? 'iw-directory-folder' : 'iw-directory-archive'),
          title:item.path, disabled:busy, onClick:() => {
            if (busy) return;
            if (folder) { directoryInput.value = item.path; browse(); }
            else importPath(item.path);
          }},
          h('span', {'data-i18n-ignore':''}, item.name),
          h('small', null, folder ? '›' : typeof item.size === 'number' && Number.isFinite(item.size) ? options.formatBytes(item.size) : ''),
          !folder && h('span', {class:'iw-source-action'}, '选择文件')),
        folder && canChooseDirectory && h('button', {type:'button', class:'iw-source-action',
          disabled:busy, onClick:() => importPath(item.path)}, '选择目录'));
    }
    function DirectoryBrowser({result}: {result: HostDirectory}) {
      const atRoot = result.parent === result.directory, canChooseDirectory = !artifact && !archiveOnly;
      const directories = result.directories || [], archives = artifact ? [] : result.archives || [], other = result.files || [];
      return h(Fragment, null,
        h('div', {class:'iw-directory-head'},
          h('button', {type:'button', disabled:busy || atRoot, 'data-at-root':String(atRoot),
            onClick:() => { if (!busy && !atRoot) { directoryInput.value = result.parent; browse(); } }}, '↑ 上一级'),
          h('span', {title:result.directory, 'data-i18n-ignore':''}, result.directory),
          canChooseDirectory && h('button', {type:'button', class:'pri iw-use-directory',
            disabled:busy, onClick:() => importPath(result.directory)}, '选择当前目录')),
        h('div', {class:'iw-directory-list'},
          directories.map(item => h(HostDirectoryRow, {key:'directory:' + item.path, item, folder:true, canChooseDirectory})),
          archives.map(item => h(HostDirectoryRow, {key:'archive:' + item.path, item, folder:false, canChooseDirectory:false})),
          other.map(item => h('div', {key:'file:' + item.name, class:'iw-directory-row iw-directory-file'},
            h('span', {title:item.name, 'data-i18n-ignore':''}, item.name),
            h('small', null, options.formatBytes(item.size)))),
          !directories.length && !archives.length && !other.length && h('p', {class:'iw-placeholder'}, '此目录为空。')));
    }
    function status(value: string) {
      feedback = value;
      controls();
    }

    function WorkspaceDialog() {
      const ready = filePreview?.mode === 'ace' || filePreview?.mode === 'text';
      const savingAllowed = ready && !busy && !reading;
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
            directory && h(DirectoryBrowser, {result:directory}))),
        h('div', {id:'iw-status-row', class:'iw-status-row'},
          h('p', {id:'iw-status', role:'status'}, feedback),
          h('button', {id:'iw-cancel', type:'button', hidden:!activeTask, disabled:cancelling, onClick:cancelTask},
            cancelling ? '正在取消…' : '取消准备')),
        h('div', {id:'iw-workspace', class:'iw-workspace', hidden:!artifact},
          h('section', {class:'iw-file-panel', 'aria-label':'镜像文件'},
            h('div', {class:'iw-file-head'}, h('strong', null, '镜像文件'),
              h('button', {id:'iw-refresh', type:'button', disabled:busy, title:'刷新文件列表', 'aria-label':'刷新文件列表', onClick:load},
              h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-refresh'})))),
            h('div', {id:'iw-files', class:'iw-files'}, h(WorkspaceFiles, null))),
          h('section', {class:'iw-preview', 'aria-label':'文件预览'},
            h('div', {id:'iw-placeholder', class:'iw-placeholder', hidden:!!filePreview}, '选择左侧文件查看内容'),
            h('section', {id:'iw-editor', hidden:!filePreview},
              h('div', {class:'iw-editor-head'},
                h('strong', {id:'iw-name', 'data-i18n-ignore':''}, filePreview?.file.name || ''),
                h('span', {id:'iw-meta', class:'log-note', 'data-i18n-ignore':''},
                  filePreview ? options.formatBytes(filePreview.file.size) : '')),
              h('p', {id:'iw-binary', class:'iw-placeholder', hidden:filePreview?.mode !== 'binary'}, '二进制文件。可上传文件替换。'),
              h('div', {id:'iw-code', class:'iw-code', hidden:filePreview?.mode !== 'ace'}),
              h('textarea', {id:'iw-text', rows:14, spellcheck:false, 'aria-label':'文件内容',
                hidden:filePreview?.mode !== 'text', readOnly:busy || reading}),
              h('div', {class:'fl-source-actions iw-edit-actions'},
                h('button', {id:'iw-replace', type:'button', disabled:busy, onClick:() => {
                  if (!busy) fileInput.click();
                }}, '上传并替换文件'),
                h('button', {id:'iw-save', class:'pri', type:'button',
                  hidden:!ready && filePreview?.mode !== 'loading', disabled:!savingAllowed, onClick:() => save('save')}, '保存为新镜像版本'),
                h('input', {id:'iw-upload', type:'file', hidden:true, onChange:replace}))))),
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
    function payload(action: ImageFileRequest['action']): ImageFileRequest {
      return {action, id:artifact?.id, path:member, revision};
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
        const result = await client.request<EditableWorkspace>(endpoint, payload('list'));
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
      const seq = generation, selected = ++readRevision;
      const current = () => seq === generation && selected === readRevision && dialog.open;
      member = file.name;
      textInput.value = '';
      const ext = (file.name.split('.').pop() || '').toLowerCase(), textual = textFormats.includes(ext);
      filePreview = {file, mode:textual ? 'loading' : 'binary'};
      reading = textual; controls();
      if (!textual) return;
      try {
        const result = await client.request<{text: string}>(endpoint, payload('read'));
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
      if (!result.artifact) throw new Error('镜像尚未准备好');
      const next = {...result.artifact, preparation_task:result.preparation_task};
      choose?.(next);
      artifact = next;
      if (keepOpen) await load();
      else dialog.close();
    }
    async function save(action: 'save' | 'replace', replacement?: string) {
      if (busy || !member || action === 'save' && (reading || !filePreview || !['ace', 'text'].includes(filePreview.mode))) return;
      const seq = generation;
      busy = true; controls();
      try {
        const data = payload(action);
        if (action === 'save') data.text = textInput.value;
        else data.replacement_id = replacement;
        const signature = JSON.stringify(data);
        if (pendingEdit?.signature !== signature) pendingEdit = {signature, id:requestKey('image-edit-')};
        data.request_id = pendingEdit.id;
        const result = await client.request<WorkspaceResult>(endpoint, data);
        if (seq === generation) { await use(result); pendingEdit = null; }
      } catch (error) {
        if (finalError(error)) pendingEdit = null;
        if (seq === generation) status(message(error));
      } finally {
        if (seq === generation) { busy = false; controls(); }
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
        const result = await client.request<WorkspaceResult>(endpoint, {...data, request_id:pendingImport.id});
        await use(result, false, '正在导入镜像…');
        pendingImport = null;
      } catch (error) {
        if (finalError(error)) pendingImport = null;
        status(message(error));
      } finally { busy = false; controls(); }
    }
    async function fork() {
      if (busy || !artifact) return;
      busy = true; controls();
      try { await use(await client.request<WorkspaceResult>(endpoint, {action:'fork', id:artifact.id}), true); }
      catch (error) { status(message(error)); }
      finally { busy = false; controls(); }
    }
    async function replace() {
      const file = fileInput.files?.[0];
      if (!file || busy) return;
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
        busy = false; await save('replace', staged.id);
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
      ++generation; files = []; directory = null; resetPreview();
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
