import type {TaskSummary} from './downloads';

export type Source = 'public' | 'internal' | 'local';
export type Chip = 'k1' | 'k3';
export type LibraryField = 'chip' | 'os' | 'variant';
export interface StoreImage {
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
export interface CatalogImage extends StoreImage {path: string}
export interface CatalogPage {entries: CatalogImage[]; sources?: {id: string}[]}
export interface ImageLibrary {artifacts: StoreImage[]; tasks?: ImageTask[]}
export interface DownloadResult {artifact?: StoreImage; download?: {name: string}; image?: {name: string}; preparation_task?: ImageTask}
export interface ImageTask extends TaskSummary {
  progress?: {phase?: string; done?: number; total?: number};
  result?: DownloadResult;
}
export interface Picker {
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
export interface ScrollPosition {dialog?: number; list?: number}
export interface SavedView {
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
export interface Choice {id: string; name: string}
export interface ReleaseGroup extends Choice {path?: string; paths?: string[]; files?: CatalogImage[]}
export interface FolderChoice {base: string; options: Choice[]; value: string}

export const osNames: Record<string, string> = {bianbu:'Bianbu', debian:'Debian', ubuntu:'Ubuntu', buildroot:'Buildroot', openharmony:'OpenHarmony'};
export function osId(value: string) {
  var match = String(value).toLowerCase().match(/(?:^|[\/_-])(bianbu|debian|ubuntu|buildroot|openharmony)/);
  return match ? match[1] : 'other';
}
export function details(item: StoreImage) {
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
export function supported(item: StoreImage) { return !/\.(?:img|raw)(?:\.|$)/i.test(item.name || '') && item.kind !== 'disk-image'; }
export function firmwareItem(item: StoreImage) {
  return item.kind === 'package' && /(?:^|[-_])firmware(?:[-_.]|$)/i.test(item.name || '');
}
export function newest(a: {name: string}, b: {name: string}) {
  // Natural numeric order, with final releases ahead of the same rc/beta/alpha.
  var x = a.name.replace(/^v(?=\d)/i, ''), y = b.name.replace(/^v(?=\d)/i, '');
  var prerelease = /^(\d+(?:\.\d+)*)(alpha|beta|rc)(\d*)$/i;
  var px = x.match(prerelease), py = y.match(prerelease);
  if (px && px[1] === y) return 1;
  if (py && py[1] === x) return -1;
  return y.localeCompare(x, undefined, {numeric:true, sensitivity:'base'});
}
export function packageFile(item: StoreImage) { return /\.(tar(?:\.(?:gz|xz|bz2|zst))?|tgz|zip|7z|directory)$/i.test(item.name || ''); }
export function isSource(value: unknown): value is Source {
  return value === 'local' || value === 'public' || value === 'internal';
}
