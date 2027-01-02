// Repository browsing and durable cache downloads. No board write is submitted.
import type {ComponentChildren} from 'preact';
import {ImageStoreView} from './view';
import {createStorage} from './storage';
import {checkImageRetry, linkedImageRetry} from '../tasks/recovery';
import {createClient} from '../tasks/client';
import {phaseLabel} from '../tasks/presentation';
import {browseCatalog, type CatalogUpdate} from './catalog';
import {deletionMessage, imageDeleted, type ImageDeleteReceipt} from './deletion';
import {History, Progress, lookupDownload, submit, taskName, UnconfirmedDownload,
  type DownloadIntent, type ProgressRow as DownloadRow} from './downloads';
import {debianCompanion, debianSystem, details, filterLibrary, firmwareItem, isSource, libraryChoices, packageFile, supported, type CatalogPage, type Channel, type Chip,
  type Choice, type DownloadResult, type FastbootDirectory, type FolderChoice, type ImageLibrary, type ImageTask, type LibraryField,
  type Picker, type SavedView, type ScrollPosition, type Source, type StoreImage} from './model';


interface Options {
  byId(id: string): HTMLElement;
  fetch: typeof fetch;
  formatBytes(bytes: number): string;
  openTaskDetails?: (id: string) => void;
  canManageStorage?(): boolean;
}
const browser: Window = window;
const global = browser;
const {h, render, Fragment} = global.preact;
function errorMessage(error: unknown) {
  return error && typeof error === 'object' && 'message' in error && typeof error.message === 'string'
    ? error.message : String(error);
}
function create(options: Options) {
  const $ = options.byId;
  const dialog = $('image-store-dialog') as HTMLDialogElement;
  const client = createClient(options.fetch);
  const storage = createStorage($, options.fetch, () => !!options.canManageStorage?.());
  let source: Source = 'public', path = '', generation = 0, entries: StoreImage[] = [];
  let sequences: FastbootDirectory[] = [];
  let choose: ((item: StoreImage) => void) | null = null;
  const jobs = new Map<string, Promise<DownloadResult | undefined>>();
  let preparingSelection: number | undefined;
  const pendingDownloads = new Map<string, DownloadIntent>();
  const followed = new Map<string, Promise<DownloadResult | undefined>>();
  const downloads = new Map<string, DownloadRow>();
  const removals = new Set<string>();
  const preparations = new Set<string>();
  const firmwareSelections = new Map<string, boolean>();
  let pairingRows: StoreImage[] = [], downloaded = new Map<string, string>();
  let picker: Picker = {}, selectionSession = 0;
  let platform: Chip = 'k3', operatingSystem = '', channel: Channel = 'version', version = '', variant = '';
  let libraryFilters: NonNullable<SavedView['library']> = {};
  let libraryOptions = libraryChoices([]);
  let osChoices: Choice[] = [], channels: Choice[] = [], versions: Choice[] = [], variantChoices: Choice[] = [];
  let levels: FolderChoice[] = [];
  let search = '', notice = '', loading = false, organizationAvailable = false, historyOpen = false;
  let preferOrganization = false, sourceSelected = false;
  let guided = false, directories = new Map<string, Promise<CatalogPage>>();
  let folderChoices: Record<string, string> = Object.create(null);
  let viewKey = '', restoreScroll: ScrollPosition | null = null, views: Record<string, SavedView> = {};
  let historyRevision = 0;
  let catalogRows: ComponentChildren = null;
  let taskHistory: ComponentChildren = null;
  try {
    const storedViews = JSON.parse(global.localStorage.getItem('decklab-image-store-views') || '{}');
    if (storedViews && typeof storedViews === 'object') views = storedViews;
  } catch (_) {}
  function saveView() {
    if (!viewKey || !dialog.open) return;
    views[viewKey] = {source, sourceSelected, path, platform, os:operatingSystem, channel,
      version:version, variant:variant, folders:folderChoices, search, library:libraryFilters,
      scroll:restoreScroll || {dialog:dialog.scrollTop || 0, list:$('is-list').scrollTop || 0}};
    try { global.localStorage.setItem('decklab-image-store-views', JSON.stringify(views)); } catch (_) {}
  }
  function companion(item: StoreImage) {
    if (picker.fileOnly || picker.firmwareOnly || picker.ramBoot) return null;
    return debianCompanion(item, entries.concat(pairingRows));
  }
  function catalogItem(item: StoreImage) {
    if (item.kind === 'directory') return true;
    if (picker.debianChannel) return !!picker.chip && debianSystem(item, picker.chip);
    return supported(item) && (!picker.streamURL || item.kind === 'package' &&
      (firmwareItem(item) ? picker.streamFirmware === true && packageFile(item) && picker.streamURL(item.url || '') : picker.streamURL(item.url || '')));
  }
  const actions: Parameters<typeof ImageStoreView>[0]['actions'] = {
    close,
    openStorage:storage.open,
    setSource(chosen) {
      if (!isSource(chosen) || ((picker.streamURL || picker.debianChannel) && chosen === 'local') ||
          (chosen === 'internal' && !organizationAvailable)) return;
      sourceSelected = true;
      if (chosen !== source) changeSource(chosen);
    },
    setSearch(value) { search = value; editFilters(); },
    refresh() { void load(true); void loadTaskHistory(); },
    setPlatform(chip) {
      if (channel === 'custom') { search = ''; variant = ''; folderChoices = Object.create(null); }
      platform = chip; path = ''; version = ''; operatingSystem = ''; void load();
    },
    setOS(value) {
      operatingSystem = value; version = ''; variant = '';
      if (channel !== 'custom') folderChoices = Object.create(null);
      void load();
    },
    setChannel(value) {
      if (value === 'custom') operatingSystem = '';
      if (channel === 'custom' || value === 'custom') { search = ''; variant = ''; }
      channel = value; version = ''; folderChoices = Object.create(null); void load();
    },
    setVersion(value) { version = value; folderChoices = Object.create(null); void load(); },
    setVariant(value) { if (picker.debianChannel) ++selectionSession; variant = value; draw(); },
    setFolder(base, value) {
      if (channel === 'custom') {
        search = ''; variant = ''; operatingSystem = '';
        for (const key of Object.keys(folderChoices)) {
          if (key.startsWith(base + '/')) delete folderChoices[key];
        }
      }
      folderChoices[base] = value; void load();
    },
    setPath(value) { path = value; void load(); },
    setLibraryFilter(field, value) { libraryFilters[field] = value; editFilters(); },
    setHistoryOpen(open) {
      if (open === historyOpen) return;
      historyOpen = open;
      paintStore();
      if (open) void loadTaskHistory();
      else ++historyRevision;
    },
  };
  function paintStore() {
    const title = picker.debianChannel ? '测试镜像 · Debian ' + platform.toUpperCase() + (picker.debianChannel === 'daily' ? ' · Daily' : ' · Version')
      : picker.firmwareOnly ? '选择配套固件'
      : picker.fileOnly ? '选择分区文件' + (picker.partition ? ' · ' + picker.partition : '') : '镜像商店';
    const state = {title, source, testImage:!!picker.debianChannel, streaming:!!picker.streamURL, organizationAvailable, preferOrganization,
      search, loading, guided, platform, operatingSystem, osChoices, channel, channels, version, versions,
      variant, variants:variantChoices, path, levels, libraryFilters,
      libraryOptions, notice, historyOpen, showStorage:!!options.canManageStorage?.()};
    render(h(ImageStoreView, {state, actions, rows:catalogRows, history:taskHistory,
      downloads:h(Progress, {rows:[...downloads.values()], cancel:cancelDownload, open:options.openTaskDetails})}), dialog);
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
    catalogRows = imageRows(rows, source === 'local');
    paintStore();
    if (restoreScroll !== null) {
      dialog.scrollTop = Math.max(0, Number(restoreScroll.dialog) || 0);
      $('is-list').scrollTop = Math.max(0, Number(restoreScroll.list) || 0);
      restoreScroll = null;
    }
    saveView();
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
  function downloadState(item: StoreImage) { return downloaded.get(item.url || '') || item.download_state || ''; }

  function DirectoryRow({item}: {item: StoreImage}) {
    return h('div', {class:'is-row'}, h('div', {class:'is-main'},
      button(item.name + '/', () => {
        const directoryPath = item.path || '';
        if (guided) {
          // Keep OS/date/variant controls while changing the selected branch.
          return actions.setFolder(directoryPath.split('/').slice(0, -2).join('/'), directoryPath);
        }
        path = directoryPath;
        load();
      })));
  }

  async function removeImage(item: StoreImage) {
    if (!item.id || removals.has(item.id) || preparations.has(item.id) || !global.confirm('从控制机删除“' + item.name + '”？')) return;
    removals.add(item.id);
    draw();
    try {
      // The deletion API also refuses artifacts claimed by an active task.
      const receipt = await client.request<ImageDeleteReceipt>('/api/artifact-delete', {id:item.id,actor:'web'});
      if (source === 'local' && dialog.open) {
        const message = imageDeleted(receipt, item.id)
          ? deletionMessage(receipt, options.formatBytes) : '删除结果未确认，请重新检测镜像列表。';
        await loadLibrary(++generation, message);
      }
    } catch (error) {
      if (source === 'local' && dialog.open) status(errorMessage(error));
    } finally {
      removals.delete(item.id);
      if (source === 'local' && dialog.open) draw();
    }
  }

  async function prepareLocal(item: StoreImage) {
    const id = item.id, session = selectionSession;
    if (!id || preparations.has(id) || removals.has(id) || item.state !== 'ready' ||
        item.preparation_task?.flash?.recovery_required || source !== 'local' || !entries.includes(item)) return;
    preparations.add(id);
    draw();
    try {
      const task = await requestPreparation(item);
      await follow(task, item.name);
    } catch (error) {
      if (session === selectionSession && dialog.open && source === 'local') status(errorMessage(error));
    } finally {
      preparations.delete(id);
      if (session === selectionSession && dialog.open && source === 'local') draw();
    }
  }

  function ImageRow({item, local}: {item: StoreImage; local: boolean}) {
    const facts = [local ? options.formatBytes(item.size || 0) : kindLabels[item.kind || '']];
    if (!local && (item.size_label || item.size)) facts.push(item.size ? options.formatBytes(item.size) : item.size_label || '');
    if (item.modified) facts.push(item.modified);
    if (!local && !picker.streamURL && downloadState(item) === 'cached') facts.push('已缓存');
    if (!local && !picker.streamURL && downloadState(item) === 'downloading') facts.push('正在下载');
    const preparation = item.preparation_task, preparing = preparations.has(item.id || '') ||
      preparation && ['queued','running'].includes(preparation.state);
    const held = preparation?.flash?.recovery_required === true || preparation?.image_recovery_pending === true;
    if (local && (preparation || preparing)) facts.push(preparation?.image_recovery_pending ? '正在自动恢复镜像准备…' : held ? '待恢复' : preparing ? '准备中' : preparation?.state === 'completed' ? '已准备' : '准备未完成');
    if (local && item.state === 'claimed' && !preparing && !held) facts.push('正在使用');
    let annotation: import('preact').ComponentChildren = null;
    let action: import('preact').ComponentChildren = null;
    if (local) {
      const unusable = !supported(item) ? '不支持此镜像格式'
        : item.state === 'claimed' && !preparing ? '镜像正在被任务使用' : '';
      const canPrepare = !choose && !held && !preparing && !!item.id && item.state === 'ready' &&
        supported(item) && packageFile(item) && preparation?.state !== 'completed';
      action = held && preparation.id && options.openTaskDetails
        ? button('查看恢复任务', () => options.openTaskDetails?.(preparation.id))
        : h('div', {class:'is-actions'},
        canPrepare && button(preparation ? '重新准备镜像' : '准备镜像', () => void prepareLocal(item), {disabled:removals.has(item.id || '')}),
        choose && button('使用', () => selected(item), {disabled:!!unusable, title:unusable || undefined}),
        button('删除', () => removeImage(item), {disabled:held || item.state === 'claimed' || !!preparing || removals.has(item.id || '')}));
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
      const includeFirmware = !!firmware && (firmwareSelections.get(url) ?? !picker.debianChannel);
      if (firmware) annotation = h('label', null,
        h('input', {type:'checkbox', checked:includeFirmware,
          onChange:(event) => {
            if (picker.debianChannel) ++selectionSession;
            firmwareSelections.set(url, event.currentTarget.checked); draw();
          }}),
        h('span', {'data-i18n-ignore':''}, '同时选择 ' + firmware.name));
      const selection = firmware && includeFirmware ? [item, firmware] : [item];
      const allCached = selection.every(value => downloadState(value) === 'cached');
      const waiting = !allCached && selection.every(value => ['cached','downloading'].includes(downloadState(value)));
      const pending = selection.some(value => pendingDownloads.has(value.url || ''));
      const locked = !!picker.debianChannel && preparingSelection === selectionSession;
      const label = locked ? '正在准备镜像…' : pending ? '核对原下载任务' : allCached ? (choose ? '使用缓存' : '已缓存')
        : waiting ? (choose ? '等待下载并使用' : '正在下载')
        : choose ? '下载并使用' : '下载到控制机';
      action = button(label, () => startDownload(item, includeFirmware ? firmware : null), {
        disabled:!url || locked || jobs.has(url) || !pending && !choose && (allCached || waiting)
      });
    }
    return h('div', {class:'is-row'},
      h('div', {class:'is-main'}, h('strong', null, item.name), h('small', null, facts.join(' · ')), annotation), action);
  }

  function SequenceDirectory({directory}: {directory: FastbootDirectory}) {
    async function openSequence() {
      const session = selectionSession;
      try {
        await picker.openFastbootSequence?.(directory);
        if (session === selectionSession && dialog.open) close();
      } catch (error) {
        if (session === selectionSession && dialog.open) status(errorMessage(error));
      }
    }
    function downloadScript() {
      const url = URL.createObjectURL(new Blob([directory.script], {type:'text/plain;charset=utf-8'}));
      const link = document.createElement('a');
      link.href = url;
      link.download = 'fastboot.txt';
      link.click();
      global.setTimeout(() => URL.revokeObjectURL(url), 1000);
    }
    return h('details', {class:'is-row is-sequence-directory'},
      h('summary', null, h('strong', {'data-i18n-ignore':''}, directory.name), h('small', null, '自定义 Fastboot 序列')),
      h('div', {class:'is-sequence-content'},
        h('details', null, h('summary', {'data-i18n-ignore':''}, 'fastboot.txt'),
          h('pre', {'data-i18n-ignore':''}, directory.script), button('下载命令文件', downloadScript)),
        directory.files.length ? h('ul', {'aria-label':'序列文件'}, directory.files.map(file =>
          h('li', {key:file}, h('code', {'data-i18n-ignore':''}, file)))) : null,
        directory.legacy_files ? h('small', null, '此序列还通过文件编号引用了已上传的文件。') : null,
        picker.openFastbootSequence ? button('打开序列', () => void openSequence()) : null));
  }

  function imageRows(rows: StoreImage[], local: boolean) {
    const filter = search.toLowerCase();
    let matching = rows.filter(item => (local || (catalogItem(item) && item.name.toLowerCase().includes(filter)))
      && (!picker.fileOnly || item.kind === 'directory' || !packageFile(item))
      && (!picker.ramBoot || item.kind === 'directory' || /\.(?:tar\.gz|tgz|tar|zip)$/i.test(item.name) && !/[-_]firmware[-_.]/i.test(item.name))
      && (!picker.firmwareOnly || item.kind === 'directory' || (/\.(?:tar\.gz|tgz|tar|zip|directory)$/i.test(item.name) && (!picker.excludeId || item.id !== picker.excludeId))));
    if (local) {
      const library = filterLibrary(matching, filter, libraryFilters);
      matching = library.images;
      matching.sort((a,b) => Number(!!b.preparation_task?.flash?.recovery_required) - Number(!!a.preparation_task?.flash?.recovery_required));
      libraryFilters = library.filters;
      libraryOptions = library.choices;
    }
    const directories = local && !picker.fileOnly && !picker.firmwareOnly && !picker.ramBoot
      ? sequences.filter(directory => directory.name.toLowerCase().includes(filter)
          || directory.files.some(file => file.toLowerCase().includes(filter))) : [];
    const images = matching.map((item, index) => {
      const key = item.id || item.url || item.path || item.name + index;
      return item.kind === 'directory' ? h(DirectoryRow, {key, item}) : h(ImageRow, {key, item, local});
    });
    return directories.length || images.length ? [
      ...directories.map(directory => h(SequenceDirectory, {key:'sequence-'+directory.id, directory})), ...images
    ] : h('p', {class:'log-note'}, local ? '没有匹配的已下载镜像。'
      : picker.fileOnly ? '当前目录没有可直接替换的分区文件。' : '当前目录没有匹配的受支持镜像。');
  }
  function applyCatalog(update: CatalogUpdate) {
    guided = update.guided ?? guided;
    path = update.path ?? path;
    operatingSystem = update.operatingSystem ?? operatingSystem;
    osChoices = update.osChoices ?? osChoices;
    channel = update.channel ?? channel;
    channels = update.channels ?? channels;
    version = update.version ?? version;
    versions = update.versions ?? versions;
    levels = update.levels ?? levels;
    pairingRows = update.pairingRows ?? pairingRows;
    entries = update.entries ?? entries;
  }
  function changeSource(chosen: Source) {
    if (channel === 'custom') { channel = 'version'; operatingSystem = ''; search = ''; variant = ''; }
    source = chosen; path = ''; version = ''; folderChoices = Object.create(null);
    restoreScroll = null;
    directories = new Map();
    void load();
  }
  async function load(force = false) {
    if (picker.debianChannel) ++selectionSession;
    const seq = ++generation, current = source;
    if (force) { directories = new Map(); downloaded = new Map(); }
    guided = false;
    osChoices = []; channels = []; versions = []; variantChoices = []; levels = [];
    loading = true;
    entries = []; pairingRows = []; catalogRows = null;
    status(current === 'local' ? '正在读取控制机缓存…' : '正在读取镜像目录…');
    if (current === 'local') { await loadLibrary(seq); return; }
    try {
      const data = await directory(current, path, force);
      if (seq !== generation || current !== source) return;
      if (data.sources) setOrganizationAvailable(data.sources.some(item => item.id === 'internal'));
      if (seq !== generation) return;
      if (!path && data.entries.some(row => row.kind === 'directory' && row.path === platform + '/')) {
        const result = await browseCatalog({source:current, platform, operatingSystem, channel, version,
          picker, folderChoices, directory, catalogItem, force, isCurrent:() => seq === generation && current === source,
          publish(update) { applyCatalog(update); paintStore(); }});
        if (!result || seq !== generation) return;
        applyCatalog(result); draw(); status('');
      } else if (picker.debianChannel) {
        status('此镜像源没有匹配的芯片目录，请切换镜像源或使用已准备的镜像。');
      } else { entries = data.entries; draw(); status(''); }
    } catch (error) {
      if (seq === generation) { entries = []; catalogRows = null; status(errorMessage(error)); }
    } finally { if (seq === generation) { loading = false; paintStore(); } }
  }
  async function loadLibrary(seq = ++generation, completion = '') {
    loading = true;
    status('正在读取控制机缓存…');
    try {
      const grouped = !picker.fileOnly && !picker.firmwareOnly && !picker.ramBoot;
      const path = grouped ? '/api/image-library?group=fastboot-sequences' : '/api/image-library';
      const data = await client.request<ImageLibrary>(path);
      if (seq !== generation || source !== 'local') return;
      entries = data.artifacts; sequences = data.sequences || []; draw(); status(completion);
      (data.tasks || []).forEach(task => follow(task));
      for (const item of data.artifacts) {
        if (item.preparation_task?.image_recovery_pending) void follow(item.preparation_task, item.name);
      }
    } catch (error) { if (seq === generation) status(errorMessage(error)); }
    finally { if (seq === generation) { loading = false; paintStore(); } }
  }
  async function loadTaskHistory() {
    if (!historyOpen || !dialog.open) return;
    const revision = ++historyRevision;
    const current = () => revision === historyRevision && historyOpen && dialog.open;
    taskHistory = '正在读取镜像任务…';
    paintStore();
    try {
      const data = await client.request<ImageLibrary>('/api/image-library?history=1');
      if (!current()) return;
      taskHistory = h(History, {tasks:data.tasks || [], open:options.openTaskDetails});
      paintStore();
    } catch (error) {
      if (current()) { taskHistory = errorMessage(error); paintStore(); }
    }
  }
  async function cancelDownload(row: DownloadRow) {
    if (row.cancelPending) return;
    row.cancelPending = true;
    paintStore();
    try { await client.request('/api/task-cancel', {id:row.id,actor:'web'}); }
    catch (error) {
      status(errorMessage(error));
      row.cancelPending = false;
      paintStore();
    }
  }
  function follow(task: ImageTask, givenName?: string, original?: ImageTask): Promise<DownloadResult | undefined> {
    const existing = followed.get(task.id);
    if (existing) return existing;
    const preparing = task.kind === 'image-prepare', name = givenName || taskName(task);
    const row = {id:task.id, preparing, text:preparing ? '正在准备镜像…' : '正在下载…',
      cancellable:true, cancelPending:false};
    downloads.set(task.id, row);
    paintStore();
    let complete = false, refresh = preparing && !task.image_recovery_pending;
    const watcher = client.watchResult<ImageTask, DownloadResult>(task, {key:''}, current => {
      if (original) checkImageRetry(original, current);
      if (current.image_recovery_pending) {
        row.cancellable = false;
        row.text = name + ' · 正在自动恢复镜像准备…';
        paintStore();
        return;
      }
      const {phase, done = 0, total = 0} = current.progress || {};
      row.text = name + ' · ' + (phaseLabel?.(phase) || (preparing ? '准备镜像' : '控制机下载'))
        + (done > 0 || total > 0 ? '：' + options.formatBytes(done) + (total ? ' / ' + options.formatBytes(total) : '') : '');
      paintStore();
    }).then(result => {
      complete = true;
      return result ?? undefined;
    }).catch(async error => {
      if (preparing && error?.task?.id === task.id) {
        refresh = true;
        try {
          const next = await linkedImageRetry<ImageTask>(client.request, error.task);
          if (next) {
            complete = true;
            downloads.delete(task.id);
            const result = await follow(next, name, error.task);
            return result && {...result, preparation_task:next};
          }
        } catch (lookupError) {
          error = lookupError;
        }
      }
      row.text = (name ? name + ' · ' : '') + errorMessage(error);
      return undefined;
    }).finally(() => {
      followed.delete(task.id);
      if (complete) downloads.delete(task.id);
      else row.cancellable = false;
      paintStore();
      loadTaskHistory();
      // Reopening a pending task follows it again. Stop on an unreadable
      // receipt instead of repeatedly fetching the same library and task.
      if (source === 'local' && dialog.open && (complete || refresh)) void loadLibrary();
    });
    followed.set(task.id, watcher);
    return watcher;
  }
  async function findPreparation(image: StoreImage) {
    return (await client.request<ImageLibrary>('/api/image-library')).artifacts
      .find(row => row.id === image.id && row.sha256 === image.sha256)?.preparation_task;
  }
  async function requestPreparation(image: StoreImage) {
    let task: ImageTask | undefined;
    try {
      task = (await client.request<{task: ImageTask}>('/api/image-prepare', {id:image.id})).task;
    } catch (error) {
      // A lost reply must never trigger a second POST or reuse the old failure.
      task = await findPreparation(image);
      if (!task || task.id === image.preparation_task?.id) throw error;
    }
    if (!task?.id || task.kind !== 'image-prepare') throw new Error('没有可核对的镜像准备任务。');
    return task;
  }
  // Downloads return a snapshot of the preparation child. Wait for that
  // original task before returning a writable artifact to the plan editor.
  async function prepareTestImage(source: StoreImage, result: DownloadResult) {
    const image = result.artifact;
    if (!image?.id || !/^[a-f0-9]{24}$/.test(image.id) || !/^[a-f0-9]{64}$/.test(image.sha256 || '') ||
        image.name !== source.name || source.sha256 && image.sha256 !== source.sha256)
      throw new Error('下载回执与所选镜像不符。');
    let prep = result.preparation_task;
    if (!prep) {
      // An older download receipt may lack the child. Look up the sealed
      // artifact before requesting preparation, also after a lost response.
      prep = await findPreparation(image) || await requestPreparation(image);
    }
    if (prep?.kind !== 'image-prepare' || !prep.id) throw new Error('没有可核对的镜像准备任务。');
    const ready = prep.state === 'completed' ? prep.result : await follow(prep, image.name);
    if (ready?.artifact?.id !== image.id || ready.artifact.sha256 !== image.sha256)
      throw new Error('镜像尚未准备好，请核对镜像任务记录。');
    return {...image, preparation_task:{...(ready.preparation_task || prep), state:'completed', result:ready}};
  }
  async function startDownload(item: StoreImage, firmware: StoreImage | null) {
    if (!item.url || jobs.has(item.url) || preparingSelection === selectionSession) return;
    const target = choose ? {choose, session:++selectionSession} : null;
    function download(value: StoreImage) {
      const url = value.url;
      if (!url) return;
      const existing = jobs.get(url);
      if (existing) return existing;
      const pending = pendingDownloads.get(url);
      const id = () => global.crypto?.randomUUID ? global.crypto.randomUUID() : Date.now().toString(36)+'-'+Math.random().toString(36).slice(2);
      const intent: DownloadIntent = pending || {url, name:value.name, request_id:id(), actor:'web'};
      const request = pending ? lookupDownload<ImageTask>(client, intent) : submit<ImageTask>(client, intent);
      const job = request.then(task => {
        pendingDownloads.delete(url);
        if (task.state === 'completed') return task.result;
        return follow(task,value.name);
      }).then(result => {
        downloaded.set(url, result?.artifact ? 'cached' : 'uncached');
        return result;
      }).catch(error => {
        if (error instanceof UnconfirmedDownload) pendingDownloads.set(url, intent);
        throw error;
      }).finally(() => {
        jobs.delete(url);
        if (source !== 'local' && dialog.open) draw();
      });
      jobs.set(url, job);
      return job;
    }
    try {
      const selection = firmware ? [item, firmware] : [item];
      const checks = selection.filter(value => pendingDownloads.has(value.url || ''));
      const jobsToWait = (checks.length ? checks : selection).map(download);
      draw();
      const results = await Promise.all(jobsToWait);
      if (checks.length && checks.length !== selection.length) {
        if (dialog.open && results.every(result => result?.artifact)) status('已核对原下载任务。');
        return;
      }
      const [system, companionResult] = results;
      if (!system?.artifact || firmware && !companionResult?.artifact) return;
      if (target && target.session === selectionSession && choose === target.choose && dialog.open) {
        if (picker.debianChannel) {
          if (!catalogItem(item)) throw new Error('镜像与所选芯片或系统不匹配。');
          preparingSelection = target.session;
          draw();
          const preparing = [prepareTestImage(item, system)];
          if (firmware && companionResult) preparing.push(prepareTestImage(firmware, companionResult));
          const [os, fw] = await Promise.all(preparing);
          if (target.session !== selectionSession || choose !== target.choose || !dialog.open) return;
          selected(fw ? {...os, firmware:fw} : os);
          return;
        }
        const artifact: StoreImage = {...system.artifact, preparation_task:system.preparation_task};
        if (companionResult?.artifact) artifact.firmware = {...companionResult.artifact, preparation_task:companionResult.preparation_task};
        selected(artifact);
      } else if (dialog.open) status('镜像已缓存在控制机。');
    } catch (error) {
      if (target && target.session !== selectionSession) return;
      status(errorMessage(error));
      if (source !== 'local' && dialog.open) draw();
    } finally {
      if (target && preparingSelection === target.session) {
        preparingSelection = undefined;
        if (target.session === selectionSession && dialog.open) draw();
      }
    }
  }
  function open(onChoose?: ((item: StoreImage) => void) | null, configuration?: Picker) {
    saveView();
    ++selectionSession; picker = configuration || {}; directories = new Map(); downloaded = new Map();
    sequences = [];
    firmwareSelections.clear();
    choose = typeof onChoose === 'function' ? onChoose : null;
    const forced = isSource(picker.source) ? picker.source : '';
    viewKey = picker.streamURL ? 'stream' : picker.fileOnly ? 'partition' : picker.firmwareOnly ? 'firmware' : forced || 'store';
    if (picker.debianChannel || picker.onClose) viewKey = '';
    const saved: SavedView = !viewKey ? {} : picker.fromStream && views.stream || views[viewKey] || (picker.streamURL && views.store) || {};
    const remote = preferOrganization ? 'internal' : 'public';
    // Older views saved 'public' even when the user never chose a source.
    // New implicit defaults follow the current edition and configuration.
    sourceSelected = !!forced || saved.sourceSelected === true || saved.source === 'local' ||
      (saved.sourceSelected === undefined && saved.source === 'internal');
    source = forced || (isSource(saved.source) && sourceSelected
      ? saved.source : picker.fileOnly || picker.firmwareOnly ? 'local' : remote);
    if (picker.streamURL && source === 'local') source = remote;
    const sameSource = source === saved.source;
    path = sameSource && saved.path || ''; platform = saved.platform === 'k1' ? 'k1' : 'k3';
    if ((picker.streamURL || picker.debianChannel) && (picker.chip === 'k1' || picker.chip === 'k3') && picker.chip !== platform) {
      platform = picker.chip;
      path = '';
    }
    const changedCustom = saved.channel === 'custom' && (!sameSource || platform !== saved.platform);
    operatingSystem = changedCustom ? '' : saved.os || '';
    channel = sameSource && source === 'internal' && saved.channel === 'custom' ? 'custom'
      : saved.channel === 'daily' ? 'daily' : 'version';
    if (picker.debianChannel) {
      operatingSystem = 'debian';
      channel = picker.debianChannel;
    }
    version = sameSource && saved.version || ''; variant = changedCustom ? '' : saved.variant || '';
    libraryFilters = Object.assign({}, saved.library);
    folderChoices = Object.assign(Object.create(null), sameSource && !changedCustom && saved.folders);
    ++historyRevision;
    historyOpen = false;
    taskHistory = null;
    search = changedCustom ? '' : saved.search || '';
    restoreScroll = sameSource && !changedCustom && saved.scroll || {};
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
  dialog.addEventListener('close', () => {
    if (!dialog.open) picker.onClose?.();
  });
  if (global.addEventListener) global.addEventListener('pagehide', saveView);
  paintStore();
  function setOrganizationAvailable(available: boolean, preferred = preferOrganization) {
    const prefer = available && preferred;
    if (organizationAvailable === available && preferOrganization === prefer) return;
    organizationAvailable = available;
    preferOrganization = prefer;
    // Access information may arrive after the first catalog request.
    const remote = prefer ? 'internal' : 'public';
    if (dialog.open && !sourceSelected && source !== 'local' && source !== remote) {
      changeSource(remote);
      return;
    }
    if (dialog.open) paintStore();
  }
  function refreshAccess() {
    storage.updateAccess();
    if (dialog.open) paintStore();
  }
  function refreshLibrary() {
    if (dialog.open && source === 'local') void loadLibrary();
  }
  return {open, setOrganizationAvailable, openStorage:storage.open, refreshAccess, refreshLibrary};
}

export const imageStore = {create};
