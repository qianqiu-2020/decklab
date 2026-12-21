import {details, newest, osId, osNames, supported, type CatalogImage, type CatalogPage,
  type Choice, type Chip, type FolderChoice, type Picker, type ReleaseGroup, type Source, type StoreImage} from './model';

type Channel = 'version' | 'daily';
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
  const {directory, isCurrent:valid, publish, source:current, platform, picker, folderChoices, catalogItem, force} = options;
  let {operatingSystem, channel, version} = options;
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
    return {guided:false, path:platform + '/', entries:board.entries};
  }
  if (!families.includes(operatingSystem)) operatingSystem = families.includes('bianbu') ? 'bianbu' : families[0];
  const osChoices = families.map(id => ({id,name:osNames[id] || '其他系统'}));
  const availableChannels: {id: 'version' | 'daily'; name: string}[] = [];
  var releaseRoots = releases.filter(function (row) { return row.kind === 'directory' && osId(row.name) === operatingSystem; });
  if (releaseRoots.length || releases.some(function (row) { return details(row).os === operatingSystem; })) availableChannels.push({id:'version',name:'版本'});
  if (dailyRoot) availableChannels.push({id:'daily',name:'Daily'});
  if (!availableChannels.some(row => row.id === channel)) channel = availableChannels[0]?.id || 'version';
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
  groups.sort(function (a, b) {
    const directoryFirst = Number(!a.path && !a.paths) - Number(!b.path && !b.paths);
    if (channel === 'daily') return Number(!a.paths) - Number(!b.paths) || directoryFirst || newest(a, b);
    return newest(a, b) || directoryFirst;
  });
  if (!groups.some(function (group) { return group.id === version; })) version = groups.length ? groups[0].id : '';
  publish({version, versions:groups});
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
  const levels: FolderChoice[] = [];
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
    publish({levels:levels.slice()});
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
  const entries = rows.filter(function (row) { return row.kind === 'directory' || channel !== 'daily' || details(row).os === operatingSystem; });
  return {pairingRows:branchFiles, entries};
}
