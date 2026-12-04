// Repository browsing and durable cache downloads. No board write is submitted.
const deckLabImageStore = (function (browser: Window) {
  'use strict';
  type Source = 'public' | 'internal' | 'local';
  type Chip = 'k1' | 'k3';
  type LibraryField = 'chip' | 'os' | 'variant';
  interface StoreImage {
    name: string;
    id?: string;
    kind?: string;
    path?: string;
    url?: string;
    size?: number;
    size_label?: string;
    modified?: string;
    download_state?: string;
    state?: string;
    preparation_task?: ImageTask;
    firmware?: StoreImage;
    norFirmware?: boolean;
  }
  interface CatalogImage extends StoreImage {path: string}
  interface CatalogPage {entries: CatalogImage[]; sources?: {id: string}[]}
  interface ImageLibrary {artifacts: StoreImage[]; tasks?: ImageTask[]}
  interface DownloadResult {artifact?: StoreImage; download?: {name: string}; image?: {name: string}; preparation_task?: ImageTask}
  interface ImageTask {
    id: string;
    kind?: string;
    state: string;
    created?: number;
    progress?: {phase?: string; done?: number; total?: number};
    result?: DownloadResult;
  }
  interface ImageStoreClient {
    request<T>(path: string, payload?: object): Promise<T>;
    watch(task: ImageTask, context: {key: string}, update: (task: ImageTask) => void): Promise<DownloadResult | undefined>;
  }
  interface Picker {
    source?: Source;
    chip?: Chip;
    partition?: string;
    fileOnly?: boolean;
    firmwareOnly?: boolean;
    ramBoot?: boolean;
    excludeId?: string;
    serial?: string;
    streamURL?: (url: string) => boolean;
    streamFirmware?: boolean;
    fromStream?: boolean;
  }
  interface ScrollPosition {dialog?: number; list?: number}
  interface SavedView {
    source?: Source;
    path?: string;
    platform?: Chip;
    os?: string;
    channel?: 'version' | 'daily';
    version?: string;
    variant?: string;
    folders?: Record<string, string>;
    search?: string;
    library?: Partial<Record<LibraryField, string>>;
    scroll?: ScrollPosition;
  }
  interface Choice {id: string; name: string}
  interface ReleaseGroup extends Choice {path?: string; paths?: string[]; files?: CatalogImage[]}
  interface FolderChoice {base: string; options: Choice[]; value: string}
  interface DownloadRow {id: string; preparing: boolean; text: string; cancellable: boolean; cancelPending: boolean}
  interface Options {
    byId(id: string): HTMLElement;
    fetch: typeof fetch;
    formatBytes(bytes: number): string;
    openTaskDetails?: (id: string) => void;
  }
  interface StoreGlobals {
    DeckLabImageStore: {create: typeof create};
    DeckLabTasks: {
      createClient(fetch: typeof browser.fetch): ImageStoreClient;
      phaseLabel?: (phase?: string) => string;
    };
  }
  type SelectEvent = import('preact').TargetedEvent<HTMLSelectElement>;
  const global = browser as Window & StoreGlobals;
  const {h, render, Fragment} = global.preact;
  function errorMessage(error: unknown) {
    return error && typeof error === 'object' && 'message' in error && typeof error.message === 'string'
      ? error.message : String(error);
  }
  function isSource(value: unknown): value is Source {
    return value === 'local' || value === 'public' || value === 'internal';
  }

  function create(options: Options) {
    const $ = options.byId;
    const dialog = $('image-store-dialog') as HTMLDialogElement;
    // Previously installed pages supply the former inline controls.
    dialog.textContent = '';
    const client = global.DeckLabTasks.createClient(options.fetch);
    let source: Source = 'public', path = '', generation = 0, entries: StoreImage[] = [];
    let choose: ((item: StoreImage) => void) | null = null;
    const jobs = new Map<string, Promise<DownloadResult | undefined>>();
    const followed = new Map<string, Promise<DownloadResult | undefined>>();
    const downloads = new Map<string, DownloadRow>();
    const removals = new Set<string>();
    const firmwareSelections = new Map<string, boolean>();
    let pairingRows: StoreImage[] = [], downloaded = new Map<string, string>(), unknown = false;
    let picker: Picker = {}, selectionSession = 0;
    let platform: Chip = 'k3', operatingSystem = '', channel: 'version' | 'daily' = 'version', version = '', variant = '';
    let libraryFilters: NonNullable<SavedView['library']> = {};
    const libraryChoices: Partial<Record<LibraryField, Choice[]>> = {};
    let osChoices: Choice[] = [], channels: Choice[] = [], versions: Choice[] = [], variantChoices: Choice[] = [];
    let levels: FolderChoice[] = [];
    let search = '', notice = '', loading = false, organizationAvailable = false, historyOpen = false;
    let guided = false, directories = new Map<string, Promise<CatalogPage>>();
    let folderChoices: Record<string, string> = Object.create(null);
    let viewKey = '', restoreScroll: ScrollPosition | null = null, views: Record<string, SavedView> = {};
    var historyRevision = 0;
    try {
      const storedViews = JSON.parse(global.localStorage.getItem('decklab-image-store-views') || '{}');
      if (storedViews && typeof storedViews === 'object') views = storedViews;
    } catch (_) {}
    function saveView() {
      if (!viewKey || !dialog.open) return;
      views[viewKey] = {source:source, path:path, platform:platform, os:operatingSystem, channel:channel,
        version:version, variant:variant, folders:folderChoices, search, library:libraryFilters,
        scroll:restoreScroll || {dialog:dialog.scrollTop || 0, list:$('is-list').scrollTop || 0}};
      try { global.localStorage.setItem('decklab-image-store-views', JSON.stringify(views)); } catch (_) {}
    }
    const osNames: Record<string, string> = {bianbu:'Bianbu', debian:'Debian', ubuntu:'Ubuntu', buildroot:'Buildroot', openharmony:'OpenHarmony'};
    function osId(value: string) {
      var match = String(value).toLowerCase().match(/(?:^|[\/_-])(bianbu|debian|ubuntu|buildroot|openharmony)/);
      return match ? match[1] : 'other';
    }
    function details(item: StoreImage) {
      var name = item.name || '', date = name.match(/(?:^|[-_])(20\d{6})(?:\d{4,6})?(?=[-_.]|$)/);
      var release = name.match(/(?:^|[-_])(v\d+(?:\.\d+)*(?:(?:alpha|beta|rc)\d*)?)/i);
      var desktop = name.match(/(?:^|[-_])(lxqt|gnome|xfce|xfce4|minimal|desktop|server|firmware|agentic|cloud)(?=[-_.]|$)/i);
      var variants: Record<string, string> = {lxqt:'LXQt',gnome:'GNOME',xfce:'XFCE',xfce4:'XFCE',minimal:'Minimal',desktop:'Desktop',
        server:'Server',firmware:'Firmware',agentic:'Agentic',cloud:'Cloud'};
      var identity = name + '/' + (item.path || '');
      var chip = identity.match(/(?:^|[\/_-])(k[13])(?=[\/_\-.]|$)/i);
      return {chip:chip ? chip[1].toUpperCase() : '未知芯片',
        os:osId(identity), date:date ? date[1] : '',
        release:release ? release[1] : '', variant:desktop ? variants[desktop[1].toLowerCase()] : '其他变体'};
    }
    function companion(item: StoreImage): StoreImage | null {
      if (picker.fileOnly || picker.firmwareOnly || picker.ramBoot || osId(item.name) !== 'debian' || /[-_]firmware[-_.]/i.test(item.name)) return null;
      function identity(value: StoreImage) {
        var info = details(value), chip = value.name.match(/(?:^|[-_])(k[13])(?=[-_.]|$)/i);
        var major = value.name.match(/debian[-_](\d+)/i);
        return chip && major ? [info.os, major[1], chip[1].toLowerCase(), info.release.toLowerCase()].join('|') : '';
      }
      var info = details(item), key = identity(item);
      if (!key || !info.date && !info.release) return null;
      var candidates = entries.concat(pairingRows).filter(function (value) {
        return value.url && value.kind === 'package' && /[-_]firmware[-_.]/i.test(value.name || '')
          && supported(value) && identity(value) === key && (info.release || details(value).date === info.date);
      });
      candidates = Array.from(new Map(candidates.map(function (value) { return [value.url, value]; })).values());
      if (candidates.length < 2) return candidates[0] || null;
      if (!info.release || !info.date) return null;
      // Prefer the closest preceding build in the same batch when a release
      // contains multiple firmware builds. A cross-date fallback needs a unique match.
      function seconds(value: StoreImage) {
        var time = value.name.match(/(?:^|[-_])20\d{6}([01]\d|2[0-3])([0-5]\d)([0-5]\d)?(?=[-_.]|$)/);
        return time ? Number(time[1])*3600 + Number(time[2])*60 + Number(time[3] || 0) : NaN;
      }
      var builtAt = seconds(item);
      var ranked = candidates.filter(function (value) { return details(value).date === info.date; })
        .map(function (row) { return {row:row, gap:builtAt-seconds(row)}; })
        .filter(function (match) { return match.gap >= 0 && match.gap <= 3600; })
        .sort(function (a,b) { return a.gap-b.gap; });
      return ranked.length && (ranked.length === 1 || ranked[0].gap < ranked[1].gap) ? ranked[0].row : null;
    }
    function supported(item: StoreImage) { return !/\.(?:img|raw)(?:\.|$)/i.test(item.name || '') && item.kind !== 'disk-image'; }
    function firmwareItem(item: StoreImage) {
      return item.kind === 'package' && /(?:^|[-_])firmware(?:[-_.]|$)/i.test(item.name || '');
    }
    function catalogItem(item: StoreImage) {
      if (item.kind === 'directory') return true;
      return supported(item) && (!picker.streamURL || item.kind === 'package' &&
        (firmwareItem(item) ? picker.streamFirmware && packageFile(item) && picker.streamURL(item.url || '') : picker.streamURL(item.url || '')));
    }
    function newest(a: {name: string}, b: {name: string}) {
      // Natural numeric order, with final releases ahead of the same rc/beta/alpha.
      var x = a.name.replace(/^v(?=\d)/i, ''), y = b.name.replace(/^v(?=\d)/i, '');
      var prerelease = /^(\d+(?:\.\d+)*)(alpha|beta|rc)(\d*)$/i;
      var px = x.match(prerelease), py = y.match(prerelease);
      if (px && px[1] === y) return 1;
      if (py && py[1] === x) return -1;
      return y.localeCompare(x, undefined, {numeric:true, sensitivity:'base'});
    }
    function tabs(values: Choice[], current: string, action: (value: string) => void) {
      return values.map(value => h('button', {type:'button', key:value.id, 'aria-pressed':String(value.id === current),
        onClick:() => action(value.id)}, value.name));
    }
    function choiceOptions(groups: Choice[], markLatest = false) {
      return groups.map((group, index) => h('option', {key:group.id, value:group.id},
        group.name + (index === 0 && markLatest ? ' · 最新' : '')));
    }
    function paintStore() {
      const local = source === 'local', streaming = !!picker.streamURL;
      const title = picker.firmwareOnly ? '选择配套固件'
        : picker.fileOnly ? '选择分区文件' + (picker.partition ? ' · ' + picker.partition : '') : '镜像商店';
      const localLabels = {chip:'筛选已下载镜像的芯片', os:'筛选已下载镜像的系统', variant:'筛选已下载镜像的变体'};
      render(h(Fragment, null,
        h('div', {class:'agent-share-head'}, h('strong', {id:'is-title'}, title),
          h('button', {id:'is-close', type:'button', onClick:close}, '关闭')),
        h('div', {class:'is-toolbar'},
          h('select', {id:'is-source', 'aria-label':'镜像来源', value:source, onChange:(event: SelectEvent) => {
            const chosen = event.currentTarget.value;
            if (!isSource(chosen) || (streaming && chosen === 'local') || (chosen === 'internal' && !organizationAvailable)) return;
            source = chosen; path = ''; version = ''; directories = new Map(); void load();
          }},
            h('option', {value:'public'}, '公开镜像'),
            h('option', {value:'internal', disabled:!organizationAvailable}, '组织镜像'),
            h('option', {value:'local', hidden:streaming, disabled:streaming}, '已下载')),
          h('input', {id:'is-search', type:'text', value:search, placeholder:'搜索当前版本', 'aria-label':'搜索镜像',
            onInput:event => { search = event.currentTarget.value; editFilters(); }}),
          h('button', {id:'is-refresh', type:'button', disabled:loading,
            onClick:() => { void load(true); void loadTaskHistory(); }}, '刷新')),
        h('section', {id:'is-catalog', 'aria-label':'镜像分类', hidden:!guided},
          h('div', {class:'is-platform'}, h('label', null, '芯片 ',
            h('select', {id:'is-platform', 'aria-label':'芯片', value:platform, onChange:(event: SelectEvent) => {
              platform = event.currentTarget.value === 'k1' ? 'k1' : 'k3';
              path = ''; version = ''; operatingSystem = ''; void load();
            }}, h('option', {value:'k3'}, 'K3'), h('option', {value:'k1'}, 'K1')))),
          h('div', {id:'is-os', class:'is-tabs', 'aria-label':'操作系统'}, tabs(osChoices, operatingSystem, value => {
            operatingSystem = value; version = ''; variant = ''; folderChoices = Object.create(null); void load();
          })),
          h('div', {class:'is-release-toolbar'},
            h('div', {id:'is-channel', class:'is-tabs', 'aria-label':'发布类型'}, tabs(channels, channel, value => {
              channel = value === 'daily' ? 'daily' : 'version'; version = ''; folderChoices = Object.create(null); void load();
            })),
            h('label', {id:'is-version-label'}, h('span', {id:'is-version-caption'}, channel === 'daily' ? '日期' : '版本'), ' ',
              h('select', {id:'is-version', 'aria-label':'版本或 Daily 日期', value:version, disabled:!versions.length,
                onChange:(event: SelectEvent) => { version = event.currentTarget.value; folderChoices = Object.create(null); void load(); }},
              choiceOptions(versions, true)))),
          h('div', {id:'is-variants', class:'is-tabs is-variants', 'aria-label':'镜像变体', hidden:variantChoices.length < 3},
            tabs(variantChoices, variant, value => { variant = value; draw(); }))),
        h('nav', {id:'is-path', class:'is-path', 'aria-label':'镜像目录', hidden:local || (guided && !levels.length)},
          local ? null : guided ? levels.map((level, index) => h('label', {key:level.base}, '内容目录 ',
            h('select', {value:level.value, 'aria-label':'内容目录 ' + (index + 1),
              onChange:(event: SelectEvent) => { folderChoices[level.base] = event.currentTarget.value; void load(); }},
            choiceOptions(level.options)))) : breadcrumbItems()),
        h('div', {id:'is-local-filters', class:'is-local-filters', hidden:!local},
          libraryFacets.map(([field, label]) => h('select', {key:field, id:'is-local-' + field,
            'aria-label':localLabels[field], value:libraryFilters[field] || '', onChange:(event: SelectEvent) => {
              libraryFilters[field] = event.currentTarget.value; editFilters();
            }}, choiceOptions(libraryChoices[field] || [{id:'',name:label}])))),
        h('div', {id:'is-list', class:'is-list', 'aria-busy':loading}),
        h('p', {id:'is-status', class:'log-note', role:'status'}, notice),
        h('div', {id:'is-downloads', class:'log-note', role:'status', hidden:streaming}),
        h('details', {id:'is-task-history', class:'fl-details', open:historyOpen, onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => {
          const open = event.currentTarget.open;
          if (open === historyOpen) return;
          historyOpen = open;
          // Reconcile the native summary interaction without replacing its focused node.
          paintStore();
          if (open) return loadTaskHistory();
          ++historyRevision;
        }}, h('summary', null, '镜像任务记录'), h('div', {id:'is-task-list'})),
        h('p', {id:'is-download-note', class:'log-note', hidden:streaming},
          '镜像下载到控制机；刷写前仍需核对板型、预览范围并确认。')), dialog);
    }
    async function directory(current: Source, target: string, force?: boolean) {
      const key = current + ':' + target, cache = directories;
      let request = cache.get(key);
      if (!request) {
        request = client.request<CatalogPage>('/api/image-catalog?source=' + current + '&path=' + encodeURIComponent(target) + (force ? '&refresh=1' : ''));
        cache.set(key, request);
      }
      try { return await request; }
      catch (error) { cache.delete(key); throw error; }
    }
    function editFilters() {
      if (loading && !entries.length) {
        paintStore();
        saveView();
      } else draw();
    }
    function draw() {
      let rows = entries;
      if (guided && source !== 'local') {
        const variants = Array.from(new Set(rows.filter(row => row.kind !== 'directory' && catalogItem(row))
          .map(row => details(row).variant))).sort();
        if (variant && !variants.includes(variant)) variant = '';
        variantChoices = [{id:'',name:'全部变体'}, ...variants.map(name => ({id:name,name}))];
        rows = rows.filter(row => !variant || row.kind === 'directory' || details(row).variant === variant);
      }
      const contents = imageRows(rows, source === 'local');
      paintStore();
      render(h(Fragment, null, contents), $('is-list'));
      if (restoreScroll !== null) {
        dialog.scrollTop = Math.max(0, Number(restoreScroll.dialog) || 0);
        $('is-list').scrollTop = Math.max(0, Number(restoreScroll.list) || 0);
        restoreScroll = null;
      }
      saveView();
    }
    const libraryFacets: [LibraryField, string, (info: ReturnType<typeof details>) => string][] = [
      ['chip', '全部芯片', function (info) { return info.chip; }],
      ['os', '全部系统', function (info) { return osNames[info.os] || '其他系统'; }],
      ['variant', '全部变体', function (info) { return info.variant; }]
    ];
    function filterLibrary(rows: StoreImage[], filter: string) {
      var classified = rows.map(function (item) { return {item:item, info:details(item)}; });
      libraryFacets.forEach(function ([field, label, value]) {
        var choices = Array.from(new Set(classified.map(function (entry) { return value(entry.info); }))).sort();
        if (libraryFilters[field] && !choices.includes(libraryFilters[field])) delete libraryFilters[field];
        libraryChoices[field] = [{id:'',name:label}, ...choices.map(name => ({id:name,name}))];
      });
      return classified.filter(function ({item, info}) {
        return libraryFacets.every(function ([field, , value]) {
          return !libraryFilters[field] || libraryFilters[field] === value(info);
        }) && (item.name + ' ' + info.release + ' ' + info.date + ' ' + info.chip + ' '
          + (osNames[info.os] || '') + ' ' + info.variant).toLowerCase().includes(filter);
      }).map(function (entry) { return entry.item; });
    }
    async function catalogView(seq: number, current: Source, force?: boolean) {
      var valid = function () { return seq === generation && current === source; };
      var board = await directory(current, platform + '/', force);
      if (!valid()) return;
      var versionRoot = board.entries.find(function (row) { return row.kind === 'directory' && row.name === 'version'; });
      var dailyRoot = board.entries.find(function (row) { return row.kind === 'directory' && row.name === 'daily'; });
      var indexes = await Promise.all([versionRoot ? directory(current, versionRoot.path, force) : {entries:[]},
        dailyRoot ? directory(current, dailyRoot.path, force) : {entries:[]}]);
      if (!valid()) return;
      var releases = indexes[0].entries, daily = indexes[1].entries;
      var dates = daily.filter(function (row) { return row.kind === 'directory' && /^20\d{6}$/.test(row.name); }).sort(newest);
      var dailyFiles = dates.length ? (await directory(current, dates[0].path, force)).entries : daily;
      if (!valid()) return;
      var families = releases.filter(function (row) { return row.kind === 'directory'; }).map(function (row) { return osId(row.name); })
        .concat(daily.filter(function (row) { return row.kind === 'directory' && !/^20\d{6}$/.test(row.name); }).map(function (row) { return osId(row.name); }))
        .concat(dailyFiles.filter(function (row) { return row.kind !== 'directory' && supported(row); }).map(function (row) { return details(row).os; }));
      families = Array.from(new Set(families)).sort();
      if (!families.length) {
        // Unconventional administrator layouts stay browsable through the same API.
        guided = false; path = platform + '/'; entries = board.entries; draw(); status(''); return;
      }
      if (!families.includes(operatingSystem)) operatingSystem = families.includes('bianbu') ? 'bianbu' : families[0];
      guided = true;
      osChoices = families.map(id => ({id,name:osNames[id] || '其他系统'}));
      const availableChannels: {id: 'version' | 'daily'; name: string}[] = [];
      var releaseRoots = releases.filter(function (row) { return row.kind === 'directory' && osId(row.name) === operatingSystem; });
      if (releaseRoots.length || releases.some(function (row) { return details(row).os === operatingSystem; })) availableChannels.push({id:'version',name:'版本'});
      if (dailyRoot) availableChannels.push({id:'daily',name:'Daily'});
      if (!availableChannels.some(row => row.id === channel)) channel = availableChannels[0]?.id || 'version';
      channels = availableChannels;
      paintStore();
      let groups: ReleaseGroup[] = [], direct: CatalogImage[] = [];
      if (channel === 'version') {
        var contents = await Promise.all(releaseRoots.map(function (row) { return directory(current, row.path, force); }));
        if (!valid()) return;
        contents.forEach(function (data) {
          data.entries.forEach(function (row) {
            if (row.kind === 'directory') groups.push({id:row.path,name:row.name,path:row.path});
            else direct.push(row);
          });
        });
        direct = direct.concat(releases.filter(function (row) { return row.kind !== 'directory' && details(row).os === operatingSystem; }));
      } else {
        // Date-first daily repositories mix operating systems in each batch.
        groups = dates.map(function (row) { return {id:row.path,name:row.name,path:row.path}; });
        direct = daily.filter(function (row) { return row.kind !== 'directory'; });
        // OS-first repositories may additionally nest OS major version then dates.
        var dailyOs = daily.filter(function (row) { return row.kind === 'directory' && osId(row.name) === operatingSystem; });
        for (var dailyBranch of dailyOs) {
          var branches = (await directory(current, dailyBranch.path, force)).entries;
          if (!valid()) return;
          // OS/major-version/date is the same daily calendar as date/OS files.
          var majors = branches.filter(function (row) { return row.kind === 'directory' && !/^20\d{6}$/.test(row.name) && /^v?\d+(?:\.\d+)*$/.test(row.name); }).slice(0, 8);
          var nested = await Promise.all(majors.map(function (row) { return directory(current, row.path, force); }));
          if (!valid()) return;
          branches = branches.filter(function (row) { return !majors.includes(row); });
          nested.forEach(function (data) { branches = branches.concat(data.entries); });
          branches.forEach(function (row) {
            if (row.kind === 'directory') groups.push({id:row.path,name:row.name,path:row.path});
            else direct.push(row);
          });
        }
      }
      direct.filter(supported).forEach(function (row) {
        var info = details(row), name = [info.release, info.date].filter(Boolean).join(' · ') || '当前版本';
        var group = groups.find(function (group) { return group.id === 'files:' + name; });
        if (!group) { group = {id:'files:' + name,name:name,files:[]}; groups.push(group); }
        group.files?.push(row);
      });
      if (channel === 'daily') {
        const calendar: Record<string, Choice & {paths: string[]}> = Object.create(null);
        groups.forEach(function (group) {
          if (group.path && /^20\d{6}$/.test(group.name)) {
            if (!calendar[group.name]) calendar[group.name] = {id:'day:' + group.name,name:group.name,paths:[]};
            calendar[group.name].paths.push(group.path);
          }
        });
        groups = [...Object.values(calendar), ...groups.filter(function (group) { return !group.path || !/^20\d{6}$/.test(group.name); })];
      }
      groups.sort(function (a, b) { return (channel === 'daily' ? Number(!a.paths) - Number(!b.paths) : 0)
        || Number(!a.path && !a.paths) - Number(!b.path && !b.paths) || newest(a, b); });
      if (!groups.some(function (group) { return group.id === version; })) version = groups.length ? groups[0].id : '';
      versions = groups;
      paintStore();
      var selectedGroup = groups.find(function (group) { return group.id === version; });
      let rows: CatalogImage[] = [];
      if (selectedGroup) {
        var pages = selectedGroup.files ? [{entries:selectedGroup.files}] : await Promise.all(
          (selectedGroup.paths || (selectedGroup.path ? [selectedGroup.path] : [])).map(function (target) { return directory(current, target, force); }));
        var seen = new Set();
        pages.forEach(function (page) { page.entries.forEach(function (row) {
          var key = row.url || row.path;
          if (!seen.has(key)) { rows.push(row); seen.add(key); }
        }); });
      }
      if (!valid()) return;
      levels = [];
      paintStore();
      var branchFiles = rows.filter(function (row) { return row.kind !== 'directory'; });
      // Traverse only the selected branch, never recursively crawl old versions/days.
      for (var depth = 0; depth < 4; depth++) {
        var children = rows.filter(function (row) { return row.kind === 'directory'; }).sort(newest);
        if (!children.length) break;
        var hasFiles = rows.some(function (row) { return row.kind !== 'directory' && catalogItem(row); });
        var base = children[0].path.split('/').slice(0, -2).join('/');
        var selectedPath = folderChoices[base];
        if (!children.some(function (row) { return row.path === selectedPath; })) selectedPath = hasFiles ? '' : children[0].path;
        var choices = children.map(function (row) { return {id:row.path,name:row.name}; });
        if (hasFiles) choices.unshift({id:'',name:'当前目录'});
        levels.push({base:base, options:choices, value:selectedPath});
        paintStore();
        if (!picker.firmwareOnly && !picker.fileOnly && !picker.ramBoot && operatingSystem === 'debian') {
          var firmwarePages = await Promise.all(children.filter(function (row) {
            return /^firmware$/i.test(row.name) && row.path !== selectedPath;
          }).map(function (row) {
            return directory(current, row.path, force).catch(function () { return {entries:[]}; });
          }));
          if (!valid()) return;
          firmwarePages.forEach(function (page) {
            branchFiles = branchFiles.concat(page.entries.filter(function (row) { return row.kind !== 'directory'; }));
          });
        }
        if (!selectedPath) break;
        rows = (await directory(current, selectedPath, force)).entries;
        if (!valid()) return;
        branchFiles = branchFiles.concat(rows.filter(function (row) { return row.kind !== 'directory'; }));
      }
      pairingRows = branchFiles;
      entries = rows.filter(function (row) { return row.kind === 'directory' || channel !== 'daily' || details(row).os === operatingSystem; });
      draw(); status('');
    }
    const kindLabels: Record<string, string> = {'package':'镜像包', 'disk-image':'磁盘镜像', 'partition-file':'分区文件'};
    function button(label: string, action: () => void, props: {disabled?: boolean; title?: string} = {}) {
      return h('button', {type:'button', onClick:action, ...props}, label);
    }
    function status(value: string) { notice = value; paintStore(); }
    function selected(item: StoreImage) {
      if (!choose) return;
      ++selectionSession;
      try { choose(item); close(); return true; }
      catch (error) { status(errorMessage(error)); return false; }
    }
    function packageFile(item: StoreImage) { return /\.(tar(?:\.(?:gz|xz|bz2|zst))?|tgz|zip|7z|directory)$/i.test(item.name || ''); }
    function downloadState(item: StoreImage) { return downloaded.get(item.url || '') || item.download_state || ''; }

    function DirectoryRow({item}: {item: StoreImage}) {
      return h('div', {class:'is-row'}, h('div', {class:'is-main'},
        button(item.name + '/', () => {
          const directoryPath = item.path || '';
          if (guided) {
            // Keep OS/date/variant controls while changing the selected branch.
            folderChoices[directoryPath.split('/').slice(0, -2).join('/')] = directoryPath;
          } else path = directoryPath;
          load();
        })));
    }

    async function removeImage(item: StoreImage) {
      if (!item.id || removals.has(item.id) || !global.confirm('从控制机删除“' + item.name + '”？')) return;
      removals.add(item.id);
      draw();
      try {
        // The deletion API also refuses artifacts claimed by an active task.
        await client.request('/api/artifact-delete', {id:item.id,actor:'web'});
        if (source === 'local' && dialog.open) {
          status('镜像已从控制机缓存删除。');
          loadLibrary();
        }
      } catch (error) {
        if (source === 'local' && dialog.open) status(errorMessage(error));
      } finally {
        removals.delete(item.id);
        if (source === 'local' && dialog.open) draw();
      }
    }

    function ImageRow({item, local}: {item: StoreImage; local: boolean}) {
      const facts = [local ? options.formatBytes(item.size || 0) : kindLabels[item.kind || '']];
      if (!local && (item.size_label || item.size)) facts.push(item.size ? options.formatBytes(item.size) : item.size_label || '');
      if (item.modified) facts.push(item.modified);
      if (!local && !picker.streamURL && downloadState(item) === 'cached') facts.push('已缓存');
      if (!local && !picker.streamURL && downloadState(item) === 'downloading') facts.push('正在下载');
      const preparation = item.preparation_task, preparing = preparation && ['queued','running'].includes(preparation.state);
      if (local && preparation) facts.push(preparing ? '准备中' : preparation.state === 'completed' ? '已准备' : '准备未完成');
      if (local && item.state === 'claimed' && !preparing) facts.push('正在使用');
      let annotation: import('preact').ComponentChildren = null;
      let action: import('preact').ComponentChildren = null;
      if (local) {
        const unusable = !supported(item) ? '不支持此镜像格式'
          : item.state === 'claimed' && !preparing ? '镜像正在被任务使用' : '';
        action = h('div', {class:'is-actions'},
          choose && button('使用', () => selected(item), {disabled:!!unusable, title:unusable || undefined}),
          button('删除', () => removeImage(item), {disabled:item.state === 'claimed' || removals.has(item.id || '')}));
      } else if (picker.streamURL && firmwareItem(item)) {
        annotation = h('small', null, '按包内分区表写入 NOR。');
        action = button('填入固件 URL', () => selected({...item, norFirmware:true}));
      } else if (picker.streamURL) {
        const paired = companion(item);
        annotation = paired && h(Fragment, null,
          h('small', {'data-i18n-ignore':''}, '配套 Firmware · ' + paired.name),
          h('small', null, '配套独立固件可在极速刷机中单独选择。'));
        action = button('填入 URL', () => selected(item));
      } else {
        const url = item.url || '', firmware = companion(item);
        const includeFirmware = !!firmware && firmwareSelections.get(url) !== false;
        if (firmware) annotation = h('label', null,
          h('input', {type:'checkbox', checked:includeFirmware,
            onChange:(event) => { firmwareSelections.set(url, event.currentTarget.checked); draw(); }}),
          h('span', {'data-i18n-ignore':''}, '同时选择 ' + firmware.name));
        const selection = firmware && includeFirmware ? [item, firmware] : [item];
        const allCached = selection.every(value => downloadState(value) === 'cached');
        const waiting = !allCached && selection.every(value => ['cached','downloading'].includes(downloadState(value)));
        const label = allCached ? (choose ? '使用缓存' : '已缓存')
          : waiting ? (choose ? '等待下载并使用' : '正在下载')
          : choose ? '下载并使用' : '下载到控制机';
        action = button(label, () => startDownload(item, includeFirmware ? firmware : null), {
          disabled:!url || unknown || jobs.has(url) || !choose && (allCached || waiting)
        });
      }
      return h('div', {class:'is-row'},
        h('div', {class:'is-main'}, h('strong', null, item.name), h('small', null, facts.join(' · ')), annotation), action);
    }

    function imageRows(rows: StoreImage[], local: boolean) {
      const filter = search.toLowerCase();
      let matching = rows.filter(item => (local || (catalogItem(item) && item.name.toLowerCase().includes(filter)))
        && (!picker.fileOnly || item.kind === 'directory' || !packageFile(item))
        && (!picker.ramBoot || item.kind === 'directory' || /\.(?:tar\.gz|tgz|tar|zip)$/i.test(item.name) && !/[-_]firmware[-_.]/i.test(item.name))
        && (!picker.firmwareOnly || item.kind === 'directory' || (/\.(?:tar\.gz|tgz|tar|zip|directory)$/i.test(item.name) && (!picker.excludeId || item.id !== picker.excludeId))));
      if (local) matching = filterLibrary(matching, filter);
      return matching.length ? matching.map((item, index) => {
        const key = item.id || item.url || item.path || item.name + index;
        return item.kind === 'directory' ? h(DirectoryRow, {key, item}) : h(ImageRow, {key, item, local});
      }) : h('p', {class:'log-note'}, local ? '没有匹配的已下载镜像。'
        : picker.fileOnly ? '当前目录没有可直接替换的分区文件。' : '当前目录没有匹配的受支持镜像。');
    }
    function breadcrumbItems() {
      let prefix = '';
      const parts = path.split('/').filter(Boolean).map(part => {
        prefix += part + '/';
        return {name:part, path:prefix};
      });
      return h(Fragment, null, button('K1 / K3', () => { path = ''; load(); }),
        parts.map(part => h(Fragment, {key:part.path}, h('span', null, '/'),
          button(part.name, () => { path = part.path; load(); }))));
    }
    async function load(force = false) {
      const seq = ++generation, current = source;
      if (force) { directories = new Map(); downloaded = new Map(); }
      guided = false;
      osChoices = []; channels = []; versions = []; variantChoices = []; levels = [];
      loading = true;
      entries = []; pairingRows = [];
      status(current === 'local' ? '正在读取控制机缓存…' : '正在读取镜像目录…');
      render(null, $('is-list'));
      if (current === 'local') { await loadLibrary(seq); return; }
      try {
        const data = await directory(current, path, force);
        if (seq !== generation || current !== source) return;
        if (data.sources) {
          organizationAvailable = data.sources.some(item => item.id === 'internal');
          paintStore();
        }
        if (!path && data.entries.some(row => row.kind === 'directory' && row.path === platform + '/')) {
          await catalogView(seq, current, force);
        } else { entries = data.entries; draw(); status(''); }
      } catch (error) {
        if (seq === generation) { entries = []; render(null, $('is-list')); status(errorMessage(error)); }
      } finally { if (seq === generation) { loading = false; paintStore(); } }
    }
    async function loadLibrary(seq = ++generation) {
      loading = true;
      status('正在读取控制机缓存…');
      try {
        const data = await client.request<ImageLibrary>('/api/image-library');
        if (seq !== generation || source !== 'local') return;
        entries = data.artifacts; unknown = false; draw(); status('');
        (data.tasks || []).forEach(task => follow(task));
      } catch (error) { if (seq === generation) status(errorMessage(error)); }
      finally { if (seq === generation) { loading = false; paintStore(); } }
    }
    function taskDetails(id: string) {
      const openDetails = options.openTaskDetails;
      return openDetails && button('任务详情', () => openDetails(id));
    }
    function taskName(task: ImageTask) {
      return task.result?.artifact?.name || task.result?.download?.name || task.result?.image?.name
        || (task.kind === 'image-download' ? '下载镜像' : '准备镜像');
    }
    const taskStates: Record<string, string> = {queued:'等待执行', running:'执行中', completed:'已完成',
      failed:'失败', cancelled:'已取消', interrupted:'已中断'};

    function TaskHistoryRow({task}: {task: ImageTask}) {
      return h('div', {class:'activity-row'},
        h('strong', {'data-i18n-ignore':''}, taskName(task)),
        h('span', null, taskStates[task.state] || task.state),
        task.created && task.created > 0 ? h('time', null, new Date(task.created * 1000).toLocaleString()) : null,
        taskDetails(task.id));
    }
    async function loadTaskHistory() {
      if (!historyOpen || !dialog.open) return;
      const revision = ++historyRevision, list = $('is-task-list');
      const current = () => revision === historyRevision && historyOpen && dialog.open;
      render(h(Fragment, null, '正在读取镜像任务…'), list);
      try {
        const data = await client.request<ImageLibrary>('/api/image-library?history=1');
        if (!current()) return;
        const tasks = data.tasks || [];
        render(h(Fragment, null, tasks.length ?
          tasks.map(task => h(TaskHistoryRow, {key:task.id, task})) : '尚无镜像任务记录'), list);
      } catch (error) {
        if (current()) render(h(Fragment, null, errorMessage(error)), list);
      }
    }
    async function cancelDownload(row: DownloadRow) {
      if (row.cancelPending) return;
      row.cancelPending = true;
      drawDownloads();
      try { await client.request('/api/task-cancel', {id:row.id,actor:'web'}); }
      catch (error) {
        status(errorMessage(error));
        row.cancelPending = false;
        drawDownloads();
      }
    }
    function DownloadProgressRow({row}: {row: DownloadRow}) {
      return h('div', null, h('span', null, row.text),
        row.cancellable && button(row.preparing ? '取消准备' : '取消下载', () => cancelDownload(row), {disabled:row.cancelPending}),
        taskDetails(row.id));
    }
    function drawDownloads() {
      render(h(Fragment, null, Array.from(downloads.values(), row => h(DownloadProgressRow, {key:row.id, row}))), $('is-downloads'));
    }
    function follow(task: ImageTask, givenName?: string) {
      const existing = followed.get(task.id);
      if (existing) return existing;
      const preparing = task.kind === 'image-prepare', name = givenName || taskName(task);
      const row = {id:task.id, preparing, text:preparing ? '正在准备镜像…' : '正在下载…',
        cancellable:true, cancelPending:false};
      downloads.set(task.id, row);
      drawDownloads();
      let complete = false;
      const watcher = client.watch(task, {key:''}, current => {
        const {phase, done = 0, total = 0} = current.progress || {};
        row.text = name + ' · ' + (global.DeckLabTasks.phaseLabel?.(phase) || (preparing ? '准备镜像' : '控制机下载'))
          + (done > 0 || total > 0 ? '：' + options.formatBytes(done) + (total ? ' / ' + options.formatBytes(total) : '') : '');
        drawDownloads();
      }).then(result => {
        complete = true;
        if (source === 'local' && dialog.open) loadLibrary();
        return result;
      }).catch(error => {
        row.text = (name ? name + ' · ' : '') + errorMessage(error);
        return undefined;
      }).finally(() => {
        followed.delete(task.id);
        if (complete) downloads.delete(task.id);
        else row.cancellable = false;
        drawDownloads();
        loadTaskHistory();
      });
      followed.set(task.id, watcher);
      return watcher;
    }
    async function startDownload(item: StoreImage, firmware: StoreImage | null) {
      if (!item.url || unknown || jobs.has(item.url)) return;
      const target = choose ? {choose, session:++selectionSession} : null;
      function download(value: StoreImage) {
        const url = value.url;
        if (!url) return;
        const existing = jobs.get(url);
        if (existing) return existing;
        const id = global.crypto?.randomUUID ? global.crypto.randomUUID() : Date.now().toString(36)+'-'+Math.random().toString(36).slice(2);
        const job = client.request<{task: ImageTask}>('/api/image-download', {url,name:value.name,request_id:id,actor:'web'}).then(result => {
          if (result.task.state === 'completed') return result.task.result;
          return follow(result.task,value.name);
        }).then(result => {
          downloaded.set(url, result?.artifact ? 'cached' : 'uncached');
          return result;
        }).finally(() => {
          jobs.delete(url);
          if (source !== 'local' && dialog.open) draw();
        });
        jobs.set(url, job);
        return job;
      }
      try {
        const jobsToWait = firmware ? [download(item),download(firmware)] : [download(item)];
        draw();
        const [system, companionResult] = await Promise.all(jobsToWait);
        if (!system?.artifact || firmware && !companionResult?.artifact) return;
        if (target && target.session === selectionSession && choose === target.choose && dialog.open) {
          const artifact: StoreImage = {...system.artifact, preparation_task:system.preparation_task};
          if (companionResult?.artifact) artifact.firmware = {...companionResult.artifact, preparation_task:companionResult.preparation_task};
          selected(artifact);
        } else if (dialog.open) status('镜像已缓存在控制机。');
      } catch (error) {
        const lostSubmission = !(error && typeof error === 'object' && 'result' in error && error.result);
        if (lostSubmission) unknown = true;
        status(lostSubmission ? '提交结果未知，请打开“已下载”检查原下载任务；不会自动重新提交。' : errorMessage(error));
        if (source !== 'local' && dialog.open) draw();
      }
    }
    function open(onChoose?: ((item: StoreImage) => void) | null, configuration?: Picker) {
      saveView();
      ++selectionSession; picker = configuration || {}; directories = new Map(); downloaded = new Map();
      firmwareSelections.clear();
      choose = typeof onChoose === 'function' ? onChoose : null;
      const forced = isSource(picker.source) ? picker.source : '';
      viewKey = picker.streamURL ? 'stream' : picker.fileOnly ? 'partition' : picker.firmwareOnly ? 'firmware' : forced || 'store';
      const saved = picker.fromStream && views.stream || views[viewKey] || (picker.streamURL && views.store) || {};
      source = forced || (isSource(saved.source) ? saved.source : picker.fileOnly || picker.firmwareOnly ? 'local' : 'public');
      if (picker.streamURL && source === 'local') source = 'public';
      path = saved.path || ''; platform = saved.platform === 'k1' ? 'k1' : 'k3';
      if (picker.streamURL && (picker.chip === 'k1' || picker.chip === 'k3') && picker.chip !== platform) {
        platform = picker.chip;
        path = '';
      }
      operatingSystem = saved.os || ''; channel = saved.channel === 'daily' ? 'daily' : 'version';
      version = saved.version || ''; variant = saved.variant || '';
      libraryFilters = Object.assign({}, saved.library);
      folderChoices = Object.assign(Object.create(null), saved.folders);
      ++historyRevision;
      historyOpen = false;
      search = saved.search || '';
      restoreScroll = saved.scroll || {};
      if (!dialog.open) dialog.showModal();
      void load();
    }
    function retireView() {
      saveView();
      ++generation;
      ++selectionSession;
      ++historyRevision;
    }
    function close() {
      retireView();
      dialog.close();
    }
    dialog.addEventListener('cancel', retireView);
    if (global.addEventListener) global.addEventListener('pagehide', saveView);
    paintStore();
    return {open:open};
  }
  const registered = {create:create};
  Object.assign(global, {DeckLabImageStore:registered});
  return registered;
})(window);
