import type {ComponentChildren, TargetedEvent} from 'preact';
import type {Channel, Chip, Choice, FolderChoice, LibraryField, Source} from './model';

const {h, Fragment} = window.preact;

export interface ImageStoreViewState {
  title: string;
  source: Source;
  streaming: boolean;
  testImage: boolean;
  organizationAvailable: boolean;
  preferOrganization: boolean;
  search: string;
  loading: boolean;
  guided: boolean;
  platform: Chip;
  operatingSystem: string;
  osChoices: Choice[];
  channel: Channel;
  channels: Choice[];
  version: string;
  versions: Choice[];
  variant: string;
  variants: Choice[];
  path: string;
  levels: FolderChoice[];
  libraryFilters: Partial<Record<LibraryField, string>>;
  libraryOptions: Record<LibraryField, Choice[]>;
  notice: string;
  historyOpen: boolean;
  showStorage: boolean;
}

interface Actions {
  close(): void;
  openStorage(): void;
  setSource(source: string): void;
  setSearch(search: string): void;
  refresh(): void;
  setPlatform(platform: Chip): void;
  setOS(os: string): void;
  setChannel(channel: Channel): void;
  setVersion(version: string): void;
  setVariant(variant: string): void;
  setFolder(base: string, path: string): void;
  setPath(path: string): void;
  setLibraryFilter(field: LibraryField, value: string): void;
  setHistoryOpen(open: boolean): void;
}

type SelectEvent = TargetedEvent<HTMLSelectElement>;
const libraryLabels = {
  chip:'筛选已下载镜像的芯片',
  os:'筛选已下载镜像的系统',
  variant:'筛选已下载镜像的变体',
};

function tabs(choices: Choice[], value: string, select: (value: string) => void) {
  return choices.map(choice => h('button', {type:'button', key:choice.id, 'aria-pressed':String(choice.id === value),
    onClick:() => select(choice.id)}, choice.name));
}

function options(choices: Choice[], markLatest = false) {
  return choices.map((choice, index) => h('option', {key:choice.id, value:choice.id},
    choice.name + (index === 0 && markLatest ? ' · 最新' : '')));
}

function DirectoryPath({path, select}: {path: string; select: Actions['setPath']}) {
  const parts = path.split('/').filter(Boolean);
  return h(Fragment, null, h('button', {type:'button', onClick:() => select('')}, 'K1 / K3'),
    parts.map((name, index) => {
      const path = parts.slice(0, index + 1).join('/') + '/';
      return h(Fragment, {key:path}, h('span', null, '/'),
        h('button', {type:'button', onClick:() => select(path)}, name));
    }));
}

export function ImageStoreView({state, actions, rows, downloads, history}: {
  state: ImageStoreViewState;
  actions: Actions;
  rows: ComponentChildren;
  downloads: ComponentChildren;
  history: ComponentChildren;
}) {
  const local = state.source === 'local';
  return h(Fragment, null,
    h('div', {class:'agent-share-head'}, h('strong', {id:'is-title'}, state.title),
      h('div', {class:'is-actions'},
        state.showStorage && h('button', {id:'is-storage', type:'button', onClick:actions.openStorage}, '磁盘占用'),
        h('button', {id:'is-close', type:'button', onClick:actions.close}, '关闭'))),
    h('div', {class:'is-toolbar'},
      h('select', {id:'is-source', 'aria-label':'镜像来源', value:state.source,
        onChange:(event: SelectEvent) => actions.setSource(event.currentTarget.value)},
        (state.preferOrganization ? ['internal', 'public'] : ['public', 'internal']).map(id =>
          h('option', {key:id, value:id, disabled:id === 'internal' && !state.organizationAvailable},
            id === 'internal' ? '组织镜像' : '公开镜像')),
        h('option', {value:'local', hidden:state.streaming || state.testImage, disabled:state.streaming || state.testImage}, '已下载')),
      h('input', {id:'is-search', type:'text', value:state.search, placeholder:state.channel === 'custom' && state.guided ? '搜索当前目录' : '搜索当前版本', 'aria-label':'搜索镜像',
        onInput:event => actions.setSearch(event.currentTarget.value)}),
      h('button', {id:'is-refresh', type:'button', disabled:state.loading, onClick:actions.refresh}, '刷新')),
    h('section', {id:'is-catalog', 'aria-label':'镜像分类', hidden:!state.guided},
      !state.testImage && h('div', {class:'is-platform'}, h('label', null, '芯片 ',
        h('select', {id:'is-platform', 'aria-label':'芯片', value:state.platform,
          onChange:(event: SelectEvent) => actions.setPlatform(event.currentTarget.value === 'k1' ? 'k1' : 'k3')},
          h('option', {value:'k3'}, 'K3'), h('option', {value:'k1'}, 'K1')))),
      !state.testImage && h('div', {id:'is-os', class:'is-tabs', 'aria-label':'操作系统'}, tabs(state.osChoices, state.operatingSystem, actions.setOS)),
      h('div', {class:'is-release-toolbar'},
        !state.testImage && h('div', {id:'is-channel', class:'is-tabs', 'aria-label':'发布类型'}, tabs(state.channels, state.channel,
          value => actions.setChannel(value === 'daily' || value === 'custom' ? value : 'version'))),
        state.channel !== 'custom' && h('label', {id:'is-version-label'}, h('span', {id:'is-version-caption'}, state.channel === 'daily' ? '日期' : '版本'), ' ',
          h('select', {id:'is-version', 'aria-label':'版本或 Daily 日期', value:state.version, disabled:!state.versions.length,
            onChange:(event: SelectEvent) => actions.setVersion(event.currentTarget.value)}, options(state.versions, true)))),
      h('div', {id:'is-variants', class:'is-tabs is-variants', 'aria-label':'镜像变体', hidden:state.variants.length < 3},
        tabs(state.variants, state.variant, actions.setVariant))),
    h('nav', {id:'is-path', class:'is-path', 'aria-label':'镜像目录', hidden:local || (state.testImage || state.guided) && !state.levels.length},
      local ? null : state.guided ? state.levels.map((level, index) => h('label', {key:level.base}, '内容目录 ',
        h('select', {value:level.value, 'aria-label':'内容目录 ' + (index + 1),
          onChange:(event: SelectEvent) => actions.setFolder(level.base, event.currentTarget.value)}, options(level.options))))
        : h(DirectoryPath, {path:state.path, select:actions.setPath})),
    h('div', {id:'is-local-filters', class:'is-local-filters', hidden:!local},
      (Object.keys(libraryLabels) as LibraryField[]).map(field => h('select', {key:field, id:'is-local-' + field,
        'aria-label':libraryLabels[field], value:state.libraryFilters[field] || '',
        onChange:(event: SelectEvent) => actions.setLibraryFilter(field, event.currentTarget.value)},
        options(state.libraryOptions[field])))),
    h('div', {id:'is-list', class:'is-list', 'aria-busy':state.loading}, rows),
    h('p', {id:'is-status', class:'log-note', role:'status'}, state.notice),
    h('div', {id:'is-downloads', class:'log-note', role:'status', hidden:state.streaming}, downloads),
    h('details', {id:'is-task-history', class:'fl-details', open:state.historyOpen,
      onToggle:(event: TargetedEvent<HTMLDetailsElement>) => actions.setHistoryOpen(event.currentTarget.open)},
      h('summary', null, '镜像任务记录'), h('div', {id:'is-task-list'}, history)),
    h('p', {id:'is-download-note', class:'log-note', hidden:state.streaming},
      state.testImage ? '此处只准备镜像。返回计划后核对目标盘，确认启动才会刷写。' : '镜像下载到控制机，刷写前仍需核对板型、预览范围并确认。'));
}
