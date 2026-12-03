// Owner-only host file inspection. Edited bytes become a new reviewed image.
(function (browser: Window) {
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
  const mutableButtons = ['iw-import', 'iw-refresh', 'iw-replace', 'iw-fork', 'iw-browse', 'iw-close'];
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
    const location = $('iw-location') as HTMLDetailsElement;
    const directoryInput = $('iw-directory') as HTMLInputElement;
    const fileInput = $('iw-upload') as HTMLInputElement;
    const textInput = $('iw-text') as HTMLTextAreaElement;
    const editorHost = $('iw-code');
    const saveButton = $('iw-save') as HTMLButtonElement;
    let artifact: ImageArtifact | null = null;
    let choose: ((item: ImageArtifact) => void) | null = null;
    let files: FileEntry[] = [], directory: HostDirectory | null = null;
    let member = '', revision = '', generation = 0, readRevision = 0;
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
      render(h(Fragment, null, value), $('iw-status'));
    }
    function controls() {
      mutableButtons.forEach(id => { ($(id) as HTMLButtonElement).disabled = busy; });
      saveButton.disabled = busy || reading || !member;
      directoryInput.disabled = busy;
      render(h(WorkspaceFiles, null), $('iw-files'));
      $('iw-directories').hidden = !directory;
      render(directory ? h(DirectoryBrowser, {result:directory}) : null, $('iw-directories'));
      codeEditor?.setReadOnly(busy || reading);
    }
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
      $('iw-editor').hidden = true;
      $('iw-placeholder').hidden = false;
      ++readRevision; member = ''; reading = false;
    }
    function payload(action: ImageFileRequest['action']): ImageFileRequest {
      return {action, id:artifact?.id, path:member, revision};
    }
    async function browse() {
      const seq = ++generation, value = directoryInput.value.trim();
      status('正在读取目录…');
      try {
        const result = await client.request<HostDirectory>(endpoint, {action:'directories', directory:value});
        if (seq !== generation || !dialog.open || directoryInput.value.trim() !== value) return;
        directoryInput.value = result.directory; directory = result;
        controls(); status('');
      } catch (error) {
        if (seq === generation && directoryInput.value.trim() === value) status(message(error));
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
        $('iw-image-name').textContent = artifact.name || '';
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
      const current = () => seq === generation && selected === readRevision;
      member = file.name;
      $('iw-editor').hidden = false; $('iw-placeholder').hidden = true;
      $('iw-name').textContent = file.name; $('iw-meta').textContent = options.formatBytes(file.size); textInput.value = '';
      const ext = (file.name.split('.').pop() || '').toLowerCase(), textual = textFormats.includes(ext);
      editorHost.hidden = textInput.hidden = true;
      $('iw-binary').hidden = textual; saveButton.hidden = !textual;
      reading = textual; controls();
      if (!textual) return;
      try {
        const result = await client.request<{text: string}>(endpoint, payload('read'));
        if (!current()) return;
        textInput.value = result.text;
        const native = await editor();
        if (!current()) return;
        if (native) {
          editorHost.hidden = false;
          native.setTheme('ace/theme/' + (global.matchMedia?.('(prefers-color-scheme: dark)').matches
            ? 'tomorrow_night' : 'github'));
          native.session.setMode('ace/mode/' + (ext === 'json' ? 'json' : ['yaml', 'yml'].includes(ext) ? 'yaml' : 'text'));
          native.setValue(result.text, -1); native.clearSelection(); native.resize();
        } else textInput.hidden = false;
      } catch (error) {
        if (current()) { status(message(error)); saveButton.hidden = true; }
      } finally {
        if (current()) { reading = false; controls(); }
      }
    }
    async function use(result: WorkspaceResult, keepOpen = false, waiting = '正在准备镜像目录…') {
      if (result.task) {
        status(waiting); activeTask = result.task; $('iw-cancel').hidden = false;
        try {
          result = await client.watch(result.task, {key:''}, task => {
            activeTask = task;
            const {phase, done = 0, total} = task.progress || {};
            status((phase && (phases[phase] || phase) || waiting) +
              (total ? ' · ' + options.formatBytes(done) + ' / ' + options.formatBytes(total) : ''));
          });
        } finally { activeTask = null; $('iw-cancel').hidden = true; }
      }
      if (!result.artifact) throw new Error('镜像尚未准备好');
      const next = {...result.artifact, preparation_task:result.preparation_task};
      choose?.(next);
      artifact = next;
      if (keepOpen) await load();
      else dialog.close();
    }
    async function save(action: 'save' | 'replace', replacement?: string) {
      if (busy || !member || action === 'save' && reading) return;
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
    $('iw-cancel').addEventListener('click', () => {
      if (activeTask) client.request('/api/task-cancel', {id:activeTask.id}).catch(error => status(message(error)));
    });
    $('iw-close').addEventListener('click', () => { if (!busy) { ++generation; dialog.close(); } });
    $('iw-browse').addEventListener('click', browse);
    directoryInput.addEventListener('keydown', event => {
      if (event.key !== 'Enter' || event.isComposing || busy) return;
      event.preventDefault();
      const path = directoryInput.value.trim();
      if (!artifact && /\.(tar\.gz|tgz|tar|zip)$/i.test(path)) importPath(path);
      else browse();
    });
    $('iw-copy').addEventListener('click', () => { options.copyText(directoryInput.value); });
    $('iw-refresh').addEventListener('click', load);
    $('iw-import').addEventListener('click', () => importPath(directoryInput.value.trim()));
    $('iw-fork').addEventListener('click', fork);
    dialog.addEventListener('cancel', event => { if (busy) event.preventDefault(); else ++generation; });
    saveButton.addEventListener('click', () => save('save'));
    $('iw-replace').addEventListener('click', () => { if (!busy) fileInput.click(); });
    fileInput.addEventListener('change', replace);

    function open(selected?: ImageArtifact | null, onChoose?: (item: ImageArtifact) => void, settings?: {archiveOnly?: boolean}) {
      if (busy) return;
      artifact = selected || null; choose = onChoose || null; archiveOnly = !!settings?.archiveOnly;
      ++generation; files = []; directory = null; resetPreview();
      $('iw-title').textContent = artifact ? '镜像工作目录' : '从控制机导入镜像';
      directoryInput.placeholder = archiveOnly ? '镜像包的绝对路径' : '镜像包或解压目录的绝对路径';
      $('iw-workspace').hidden = $('iw-fork').hidden = !artifact;
      $('iw-import').hidden = !!artifact;
      $('iw-import-hint').hidden = !!artifact || !archiveOnly;
      location.open = !artifact;
      $('iw-image-name').textContent = artifact?.name || '';
      directoryInput.value = ''; status(''); controls(); dialog.showModal();
      if (artifact) load(); else browse();
    }
    return {open};
  }
  global.DeckLabImageWorkspaces = {create};
})(window);
