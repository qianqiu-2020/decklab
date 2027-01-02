import type {TaskSummary} from './downloads';

export type Source = 'public' | 'internal' | 'local';
export type Channel = 'version' | 'daily' | 'custom';
export type Chip = 'k1' | 'k3';
export type LibraryField = 'chip' | 'os' | 'variant';
export interface FastbootDirectory {
  id: string;
  revision: string;
  name: string;
  script: string;
  files: string[];
  legacy_files: number;
}
export interface StoreImage {
  name: string;
  id?: string;
  sha256?: string;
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
export interface CatalogImage extends StoreImage {path: string}
export interface CatalogPage {entries: CatalogImage[]; sources?: {id: string}[]}
export interface ImageLibrary {artifacts: StoreImage[]; tasks?: ImageTask[]; sequences?: FastbootDirectory[]}
export interface DownloadResult {artifact?: StoreImage; download?: {name: string}; image?: {name: string}; preparation_task?: ImageTask}
export interface ImageTask extends TaskSummary {
  image_recovery_pending?: boolean;
  progress?: {phase?: string; done?: number; total?: number};
  flash?: import('../tasks/recovery').ImageAttempt;
  result?: DownloadResult;
}
export interface Picker {
  onClose?: () => void;
  debianChannel?: 'daily' | 'version';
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
  openFastbootSequence?: (directory: FastbootDirectory) => Promise<void>;
}
export interface ScrollPosition {dialog?: number; list?: number}
export interface SavedView {
  source?: Source;
  sourceSelected?: boolean;
  path?: string;
  platform?: Chip;
  os?: string;
  channel?: Channel;
  version?: string;
  variant?: string;
  folders?: Record<string, string>;
  search?: string;
  library?: Partial<Record<LibraryField, string>>;
  scroll?: ScrollPosition;
}
export interface Choice {id: string; name: string}
export interface ReleaseGroup extends Choice {path?: string; paths?: string[]; files?: CatalogImage[]}
export interface FolderChoice {base: string; options: Choice[]; value: string}

export const osNames: Record<string, string> = {bianbu:'Bianbu', debian:'Debian', ubuntu:'Ubuntu', buildroot:'Buildroot', openharmony:'OpenHarmony', openeuler:'openEuler'};
export function osId(value: string) {
  var match = String(value).toLowerCase().match(/(?:^|[\/_-])(bianbu|debian|ubuntu|buildroot|openharmony|openeuler)/);
  return match ? match[1] : 'other';
}
export const unknownChip = '未知芯片';
export const unknownVariant = '其他变体';
export function details(item: Pick<StoreImage,'name'|'path'>) {
  var name = item.name || '', date = name.match(/(?:^|[-_])(20\d{6})(?:\d{4,6})?(?=[-_.]|$)/);
  var release = name.match(/(?:^|[-_])(v\d+(?:\.\d+)*(?:(?:alpha|beta|rc)\d*)?)/i);
  var desktop = name.match(/(?:^|[-_])(lxqt|gnome|xfce|xfce4|minimal|desktop|server|firmware|agentic|cloud)(?=[-_.]|$)/i);
  var variants: Record<string, string> = {lxqt:'LXQt',gnome:'GNOME',xfce:'XFCE',xfce4:'XFCE',minimal:'Minimal',desktop:'Desktop',
    server:'Server',firmware:'Firmware',agentic:'Agentic',cloud:'Cloud'};
  var identity = name + '/' + (item.path || '');
  var chip = identity.match(/(?:^|[\/_-])(k[13])(?=[\/_\-.]|$)/i);
  return {chip:chip ? chip[1].toUpperCase() : unknownChip,
    os:osId(identity), date:date ? date[1] : '',
    release:release ? release[1] : '', variant:desktop ? variants[desktop[1].toLowerCase()] : unknownVariant};
}
export function supported(item: StoreImage) { return !/\.(?:img|raw)(?:\.|$)/i.test(item.name || '') && item.kind !== 'disk-image'; }
export function firmwareItem(item: Pick<StoreImage,'name'|'kind'>) {
  return item.kind === 'package' && /(?:^|[-_])firmware(?:[-_.]|$)/i.test(item.name || '');
}
// Both release directories and direct packages ("v4.0rc2 · 20261201")
// use the same ordering. A missing patch component means zero.
const versionLabel = /^v?(\d+(?:\.\d+)*)(?:[-._]?(alpha|beta|rc)[-._]?(\d*))?(?: · (\d{8}))?$/i;
const stages = ['alpha', 'beta', 'rc', ''];
const natural = new Intl.Collator(undefined, {numeric:true, sensitivity:'base'});
export function newest(a: {name: string}, b: {name: string}) {
  const x = versionLabel.exec(a.name), y = versionLabel.exec(b.name);
  if (!x || !y) return Number(!!y) - Number(!!x) || natural.compare(b.name, a.name);
  const left = x[1].split('.'), right = y[1].split('.');
  for (let i = 0; i < Math.max(left.length, right.length); i++) {
    const order = natural.compare(right[i] || '0', left[i] || '0');
    if (order) return order;
  }
  return stages.indexOf((y[2] || '').toLowerCase()) - stages.indexOf((x[2] || '').toLowerCase())
    || natural.compare(y[3] || '0', x[3] || '0') || natural.compare(y[4] || '', x[4] || '')
    || right.length - left.length;
}
export function packageFile(item: StoreImage) { return /\.(tar(?:\.(?:gz|xz|bz2|zst))?|tgz|zip|7z|directory)$/i.test(item.name || ''); }
// A test-plan picker must never fall back to a different system, chip,
// standalone firmware or raw partition when the requested feed is empty.
export function debianSystem(item: StoreImage, chip: Chip) {
  const info = details(item);
  return info.os === 'debian' && info.chip === chip.toUpperCase() && item.kind === 'package' &&
    !!item.url && packageFile(item) && supported(item) && !firmwareItem(item);
}
export function isSource(value: unknown): value is Source {
  return value === 'local' || value === 'public' || value === 'internal';
}

function debianReleaseKey(image: StoreImage) {
  const info = details(image);
  const chip = image.name.match(/(?:^|[-_])(k[13])(?=[-_.]|$)/i);
  const major = image.name.match(/debian[-_](\d+)/i);
  return chip && major ? [info.os, major[1], chip[1].toLowerCase(), info.release.toLowerCase()].join('|') : '';
}

function buildTimeOfDay(image: StoreImage) {
  const time = image.name.match(/(?:^|[-_])20\d{6}([01]\d|2[0-3])([0-5]\d)([0-5]\d)?(?=[-_.]|$)/);
  return time ? Number(time[1]) * 3600 + Number(time[2]) * 60 + Number(time[3] || 0) : NaN;
}

export function debianCompanion(image: StoreImage, catalog: readonly StoreImage[]) {
  const firmwareName = /[-_]firmware[-_.]/i;
  if (osId(image.name) !== 'debian' || firmwareName.test(image.name)) return null;
  const info = details(image), key = debianReleaseKey(image);
  if (!key || (!info.date && !info.release)) return null;

  const matching = catalog.filter(candidate => candidate.url && candidate.kind === 'package' &&
    firmwareName.test(candidate.name) && supported(candidate) && debianReleaseKey(candidate) === key &&
    (info.release || details(candidate).date === info.date));
  const candidates = [...new Map(matching.map(candidate => [candidate.url, candidate])).values()];
  if (candidates.length < 2) return candidates[0] || null;
  if (!info.release || !info.date) return null;

  // A cross-date fallback needs a unique match. For multiple builds on the same
  // day, use the closest preceding firmware within the build batch.
  const buildTime = buildTimeOfDay(image);
  const ranked = candidates.filter(candidate => details(candidate).date === info.date)
    .map(candidate => ({candidate, gap:buildTime - buildTimeOfDay(candidate)}))
    .filter(match => match.gap >= 0 && match.gap <= 3600)
    .sort((a, b) => a.gap - b.gap);
  const [nearest, next] = ranked;
  return nearest && (!next || nearest.gap < next.gap) ? nearest.candidate : null;
}

type ImageDetails = ReturnType<typeof details>;
type LibraryFilters = NonNullable<SavedView['library']>;

function facetValues(info: ImageDetails): Record<LibraryField, string> {
  return {chip:info.chip, os:osNames[info.os] || '其他系统', variant:info.variant};
}

const allFacets = {chip:'全部芯片', os:'全部系统', variant:'全部变体'};
const fields: LibraryField[] = ['chip', 'os', 'variant'];

export function libraryChoices(catalog: readonly Record<LibraryField, string>[]) {
  function choices(field: LibraryField) {
    const values = [...new Set(catalog.map(item => item[field]))].sort();
    return [{id:'', name:allFacets[field]}, ...values.map(name => ({id:name, name}))];
  }
  return {chip:choices('chip'), os:choices('os'), variant:choices('variant')};
}

export function filterLibrary(catalog: readonly StoreImage[], search: string, saved: LibraryFilters) {
  const entries = catalog.map(image => {
    const info = details(image);
    const text = [image.name, info.release, info.date, info.chip, osNames[info.os] || '', info.variant].join(' ');
    return {image, text, values:facetValues(info)};
  });
  const choices = libraryChoices(entries.map(entry => entry.values));
  const filters = {...saved};
  for (const field of fields) {
    if (filters[field] && !choices[field].some(choice => choice.id === filters[field])) delete filters[field];
  }
  const images = entries.filter(({text, values}) => text.toLowerCase().includes(search) &&
    fields.every(field => !filters[field] || filters[field] === values[field])).map(entry => entry.image);
  return {images, filters, choices};
}
