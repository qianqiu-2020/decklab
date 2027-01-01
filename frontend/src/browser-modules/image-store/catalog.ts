import {details, firmwareItem, newest, osId, osNames, packageFile, supported, type CatalogImage, type CatalogPage, type Channel,
  type Choice, type Chip, type FolderChoice, type Picker, type ReleaseGroup, type Source, type StoreImage} from './model';

interface CatalogOptions {
  source: Source;
  platform: Chip;
  operatingSystem: string;
  channel: Channel;
  version: string;
  picker: Picker;
  folderChoices: Record<string, string>;
  force: boolean;
  directory(source: Source, path: string, force: boolean): Promise<CatalogPage>;
  catalogItem(item: StoreImage): boolean;
  isCurrent(): boolean;
  publish(update: CatalogUpdate): void;
}
export interface CatalogUpdate {
  guided?: boolean;
  path?: string;
  operatingSystem?: string;
  osChoices?: Choice[];
  channel?: Channel;
  channels?: Choice[];
  version?: string;
  versions?: Choice[];
  levels?: FolderChoice[];
  pairingRows?: StoreImage[];
  entries?: StoreImage[];
}

export async function browseCatalog(options: CatalogOptions): Promise<CatalogUpdate | undefined> {
  const {directory, isCurrent:valid, publish, source:current, platform, force} = options;
  let {operatingSystem, channel, version} = options;
  const feed = options.picker.debianChannel;
  if (feed) {
    operatingSystem = 'debian';
    channel = feed;
  }
  var board = await directory(current, platform + '/', force);
  if (!valid()) return;
  var versionRoot = feed !== 'daily' && board.entries.find(function (row) { return row.kind === 'directory' && row.name === 'version'; });
  var dailyRoot = feed !== 'version' && board.entries.find(function (row) { return row.kind === 'directory' && row.name === 'daily'; });
  const customRoot = !feed && current === 'internal' && board.entries.find(row => row.kind === 'directory' && row.name === 'custom');
  const channels: {id: Channel; name: string}[] = [];
  if (versionRoot) channels.push({id:'version',name:'版本'});
  if (dailyRoot) channels.push({id:'daily',name:'Daily'});
  // Custom packages mix systems and arbitrary names. Do not infer a latest
  // release, or read the version and daily indexes when reopening a folder.
  async function browseCustom(root: CatalogImage) {
    publish({guided:true, channel:'custom', channels, version:''});
    const page = await directory(current, root.path, force);
    if (!valid()) return;
    return browseFolders(options, page.entries, 'custom', operatingSystem);
  }
  if (customRoot) {
    channels.push({id:'custom',name:'定制'});
    if (channel === 'custom' || channels.length === 1) return browseCustom(customRoot);
    publish({guided:true, channels});
  }
  var indexes = await Promise.all([versionRoot ? directory(current, versionRoot.path, force) : {entries:[]},
    dailyRoot ? directory(current, dailyRoot.path, force) : {entries:[]}]);
  if (!valid()) return;
  var releases = indexes[0].entries, daily = indexes[1].entries;
  var dates = daily.filter(function (row) { return row.kind === 'directory' && /^20\d{6}$/.test(row.name); }).sort(newest);
  var dailyFiles = !feed && dates.length ? (await directory(current, dates[0].path, force)).entries : daily;
  if (!valid()) return;
  var families = releases.filter(function (row) { return row.kind === 'directory'; }).map(function (row) { return osId(row.name); })
    .concat(daily.filter(function (row) { return row.kind === 'directory' && !/^20\d{6}$/.test(row.name); }).map(function (row) { return osId(row.name); }))
    .concat(dailyFiles.filter(function (row) { return row.kind !== 'directory' && supported(row); }).map(function (row) { return details(row).os; }));
  families = feed ? ['debian'] : Array.from(new Set(families)).sort();
  if (!families.length) {
    if (customRoot) return browseCustom(customRoot);
    // Unconventional administrator layouts stay browsable through the same API.
    return {guided:false, path:platform + '/', entries:board.entries};
  }
  if (!families.includes(operatingSystem)) operatingSystem = families.includes('bianbu') ? 'bianbu' : families[0];
  const osChoices = families.map(id => ({id,name:osNames[id] || '其他系统'}));
  var releaseRoots = releases.filter(function (row) { return row.kind === 'directory' && osId(row.name) === operatingSystem; });
  const availableChannels = channels.filter(row => row.id !== 'version' || releaseRoots.length ||
    releases.some(entry => entry.kind !== 'directory' && details(entry).os === operatingSystem));
  if (!feed && !availableChannels.some(row => row.id === channel)) channel = availableChannels[0]?.id || 'version';
  publish({guided:true, operatingSystem, osChoices, channel, channels:availableChannels});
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
  direct.filter(row => feed ? options.catalogItem(row) : supported(row)).forEach(function (row) {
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
  groups.sort(function (a, b) {
    const directoryFirst = Number(!a.path && !a.paths) - Number(!b.path && !b.paths);
    if (feed === 'daily') {
      // Both 20261201/ and a direct v1.0.2 · 20261201 are daily batches.
      const date = (g: ReleaseGroup) => /(?:^| · )(20\d{6})$/.exec(g.name)?.[1] || '';
      return date(b).localeCompare(date(a)) || directoryFirst || newest(a, b);
    }
    if (feed === 'version') {
      // A date without a release number is not a higher release than v1.x.
      const dateOnly = (g: ReleaseGroup) => Number(/^20\d{6}$/.test(g.name));
      return dateOnly(a) - dateOnly(b) || newest(a, b) || directoryFirst;
    }
    if (channel === 'daily') return Number(!a.paths) - Number(!b.paths) || directoryFirst || newest(a, b);
    return newest(a, b) || directoryFirst;
  });
  const explicit = groups.find(group => group.id === version);
  // Date-first feeds can have a newer directory containing another OS only.
  // Check a bounded number of recent releases, without crawling the archive.
  const candidates = explicit ? [explicit] : groups.slice(0, feed ? 7 : 1);
  if (!candidates.length) {
    publish({version:'', versions:[]});
    return {levels:[], entries:[], pairingRows:[]};
  }
  for (const group of candidates) {
    if (!valid()) return;
    publish({version:group.id, versions:groups});
    const pages = group.files ? [{entries:group.files}] : await Promise.all(
      (group.paths || (group.path ? [group.path] : [])).map(target => directory(current, target, force)));
    if (!valid()) return;
    const seen = new Set(), rows: CatalogImage[] = [];
    for (const page of pages) for (const row of page.entries) {
      const key = row.url || row.path;
      if (!seen.has(key)) { rows.push(row); seen.add(key); }
    }
    const result = await browseFolders(options, rows, channel, operatingSystem);
    // Firmware cannot create its own selectable OS batch. Keep it available
    // to the existing unambiguous Debian companion matcher for direct files.
    if (feed && group.files && result) result.pairingRows = direct.filter(row =>
      firmwareItem(row) && packageFile(row) && supported(row) && details(row).chip === platform.toUpperCase());
    if (!valid() || !feed || explicit || !result ||
        result.entries?.some(row => row.kind !== 'directory' && options.catalogItem(row)) ||
        group === candidates[candidates.length - 1]) return result;
  }
}

async function browseFolders(options: CatalogOptions, rows: CatalogImage[], channel: Channel,
  operatingSystem: string): Promise<CatalogUpdate | undefined> {
  const {directory, isCurrent:valid, publish, source:current, picker, folderChoices, catalogItem, force} = options;
  const custom = channel === 'custom';
  const levels: FolderChoice[] = [];
  let branchFiles = custom ? [] : rows.filter(row => row.kind !== 'directory');
  // Traverse only the selected branch, never recursively crawl old versions/days.
  const depthLimit = custom ? Object.keys(folderChoices).length + 1 : 4;
  for (var depth = 0; depth < depthLimit; depth++) {
    var children = rows.filter(function (row) { return row.kind === 'directory'; }).sort(newest);
    if (!children.length) break;
    var showCurrent = custom || rows.some(function (row) { return row.kind !== 'directory' && catalogItem(row); });
    const preferred = picker.debianChannel && children.find(row => !/^firmware$/i.test(row.name) && osId(row.name) === 'debian')
      || picker.debianChannel && children.find(row => !/^firmware$/i.test(row.name)) || children[0];
    var base = children[0].path.split('/').slice(0, -2).join('/');
    var selectedPath = folderChoices[base];
    if (!children.some(function (row) { return row.path === selectedPath; })) selectedPath = showCurrent ? '' : preferred.path;
    var choices = children.map(function (row) { return {id:row.path,name:row.name}; });
    if (showCurrent) choices.unshift({id:'',name:'当前目录'});
    levels.push({base:base, options:choices, value:selectedPath});
    publish({levels:levels.slice()});
    if (!custom && !picker.firmwareOnly && !picker.fileOnly && !picker.ramBoot && operatingSystem === 'debian') {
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
    if (!custom) branchFiles = branchFiles.concat(rows.filter(row => row.kind !== 'directory'));
  }
  if (custom) {
    const families = [...new Set(rows.filter(row => row.kind !== 'directory' && catalogItem(row))
      .map(row => details(row).os))].sort();
    if (!families.includes(operatingSystem)) operatingSystem = '';
    const osChoices = [{id:'',name:'全部系统'}, ...families.map(id => ({id,name:osNames[id] || '其他系统'}))];
    const entries = rows.filter(row => row.kind === 'directory' || !operatingSystem || details(row).os === operatingSystem);
    return {operatingSystem, osChoices, entries, pairingRows:rows};
  }
  const entries = rows.filter(function (row) { return row.kind === 'directory' || channel !== 'daily' || details(row).os === operatingSystem; });
  return {levels, pairingRows:branchFiles, entries};
}
