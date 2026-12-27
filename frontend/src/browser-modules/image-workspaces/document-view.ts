export interface FileEntry {name: string; size: number}
export interface Preview {file: FileEntry; mode: 'loading' | 'binary' | 'large' | 'ace' | 'text' | 'failed'}

interface Props {
  files: FileEntry[];
  member: string;
  preview: Preview | null;
  visible: boolean;
  editInPlace: boolean;
  busy: boolean;
  reading: boolean;
  formatBytes(bytes: number): string;
  refresh(): void;
  select(file: FileEntry): void;
  save(): void;
  chooseReplacement(): void;
  replace(): void;
}

function fileGroups(files: FileEntry[]) {
  const groups = new Map<string, {name: string; files: FileEntry[]}>();
  const ordered: (FileEntry | {name: string; files: FileEntry[]})[] = [];
  for (const file of files) {
    const parent = file.name.slice(0, Math.max(0, file.name.lastIndexOf('/')));
    if (!parent) { ordered.push(file); continue; }
    let group = groups.get(parent);
    if (!group) {
      group = {name:parent, files:[]};
      groups.set(parent, group);
      ordered.push(group);
    }
    group.files.push(file);
  }
  return ordered;
}

export function DocumentView({files, member, preview, visible, busy, reading, editInPlace, formatBytes,
    refresh, select, save, chooseReplacement, replace}: Props) {
  const {h} = window.preact;
  const ready = preview?.mode === 'ace' || preview?.mode === 'text';
  const fileButton = (file: FileEntry) => h('button', {key:file.name, type:'button', class:'iw-file-row',
    'data-i18n-ignore':'', title:file.name, disabled:busy, 'aria-pressed':String(file.name === member),
    onClick:() => select(file)},
    h('span', null, file.name.split('/').pop()), h('small', null, formatBytes(file.size)));
  return h('div', {id:'iw-workspace', class:'iw-workspace', hidden:!visible},
    h('section', {class:'iw-file-panel', 'aria-label':'镜像文件'},
      h('div', {class:'iw-file-head'}, h('strong', null, '镜像文件'),
        h('button', {id:'iw-refresh', type:'button', disabled:busy, title:'刷新文件列表', 'aria-label':'刷新文件列表',
          onClick:refresh}, h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-refresh'})))),
      h('div', {id:'iw-files', class:'iw-files'}, fileGroups(files).map(entry => 'files' in entry
        ? h('details', {key:'folder:' + entry.name, class:'iw-folder', open:true},
          h('summary', {'data-i18n-ignore':''}, entry.name + '/'), entry.files.map(fileButton))
        : fileButton(entry)))),
    h('section', {class:'iw-preview', 'aria-label':'文件预览'},
      h('div', {id:'iw-placeholder', class:'iw-placeholder', hidden:!!preview}, '选择左侧文件查看内容'),
      h('section', {id:'iw-editor', hidden:!preview},
        h('div', {class:'iw-editor-head'},
          h('strong', {id:'iw-name', 'data-i18n-ignore':''}, preview?.file.name || ''),
          h('span', {id:'iw-meta', class:'log-note', 'data-i18n-ignore':''},
            preview ? formatBytes(preview.file.size) : '')),
        h('p', {id:'iw-binary', class:'iw-placeholder', hidden:preview?.mode !== 'binary'},
          '无法按 UTF-8 文本预览。可上传文件替换。'),
        preview?.mode === 'large' && h('p', {class:'iw-placeholder'}, '文件超过 1 MiB，无法预览。可上传文件替换。'),
        h('div', {id:'iw-code', class:'iw-code', hidden:preview?.mode !== 'ace'}),
        h('textarea', {id:'iw-text', rows:14, spellcheck:false, 'aria-label':'文件内容',
          hidden:preview?.mode !== 'text', readOnly:busy || reading}),
        h('div', {class:'fl-source-actions iw-edit-actions'},
          h('button', {id:'iw-replace', type:'button', disabled:busy, onClick:chooseReplacement},
            editInPlace ? '上传并覆盖文件' : '上传并替换文件'),
          h('button', {id:'iw-save', class:'pri', type:'button', hidden:!ready && preview?.mode !== 'loading',
            disabled:!ready || busy || reading, onClick:save}, editInPlace ? '保存到当前目录' : '保存为新镜像版本'),
          h('input', {id:'iw-upload', type:'file', hidden:true, onChange:replace})))));
}
