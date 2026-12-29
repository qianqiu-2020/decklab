import type {FlashFirmwareTable} from './catalogue';
import {requireFlashImageArtifact} from './image-inputs';
import type {FlashImageArtifact, FlashImageMode, FlashImageStoreOpen} from './image-inputs';
import type {FlashWorkspaceFlow} from './workspace';

/* Companion firmware, temporary loader and embedded controller choices for a flash plan. */
export interface FlashFirmwareInputView {
  flow: FlashWorkspaceFlow; mode: FlashImageMode; primary?: FlashImageArtifact; packaged: boolean; norOnly: boolean; k1NorUnavailable: boolean;
  loaderSources: string[]; active: boolean; selecting: boolean; pending: boolean;
  workspace: boolean; observing: boolean; pickingImage: boolean; retryLocked: boolean;
  companionNor: boolean; companionIssue: string; preparation?: FlashFirmwareJob; cancelling: boolean; ecSource?: string; ec?: {version_text: string};
}
export interface FlashFirmwareArtifact {id: string; name: string}
export interface FlashFirmwareJob {id?: string; state: string; error?: string}

export function sameFlashImage(primary?: FlashImageArtifact, other?: FlashImageArtifact) {
  return !!primary?.sha256 && /^[a-f0-9]{64}$/i.test(primary.sha256)
    && primary.sha256.toLowerCase() === other?.sha256?.toLowerCase();
}

export const {mountFirmwareInputs} = (function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  type Mode = FlashImageMode;
  type Artifact = FlashImageArtifact;
  type Job = FlashFirmwareJob;
  interface PickScope {primary: string; serial: string; current(): boolean}
  type Choose = (artifact: Artifact) => void;
  interface Options {
    byId(id: string): HTMLElement;
    scope(): PickScope;
    store?: FlashImageStoreOpen;
    upload(input: HTMLInputElement, choose: Choose): void;
    accept(artifact: Artifact): void;
    select(artifact?: Artifact): void;
    selectTable(): void;
    firmwareOnly(artifact: Artifact): void;
    cancel(id: string): void;
    retry(id: string): void;
    loaderChanged(): void;
    ecChanged(): void;
    error(message: string): void;
  }
  type View = FlashFirmwareInputView;
  const accepts = (name: string) => /\.(?:tar\.gz|tgz|tar|zip|directory)$/i.test(name);
  const loaders: Record<string, string> = {builtin:'DeckLab 内置', image:'镜像自带'};
  function firmwareStatus(value: string, job: Job | undefined, cancelling: boolean) {
    if (!value) return '';
    if (value.startsWith('table:') || job?.state === 'completed') return tr('配套固件已准备');
    if (job?.state === 'cancelled') return tr('已取消配套固件准备，可更换固件。');
    if (job?.state === 'failed' || job?.state === 'interrupted') return job.error || tr('配套固件准备失败');
    return tr(cancelling ? '正在取消配套固件准备…' : '正在准备配套固件…');
  }
  function mountFirmwareInputs(options: Options) {
    const $ = options.byId, firmwareField = $('fl-firmware-field'), loaderField = $('fl-loader-field'), ecField = $('fl-ec-field');
    for (const host of [firmwareField, loaderField, ecField]) host.textContent = '';
    let packages: Artifact[] = [], tables: string[] = [], choice = '', loader = '', ecSource = '', ecChecked = true;
    let view: View | undefined, pickRevision = 0, nativePick: ReturnType<typeof startPick> | undefined;

    function startPick() {
      const scope = options.scope(), revision = ++pickRevision;
      function validate() {
        if (revision !== pickRevision || !scope.current()) throw new Error(tr('当前镜像或板卡已变化，请重新选择配套固件。'));
      }
      return {scope, validate, accept:(artifact: Artifact) => { validate(); options.accept(artifact); }};
    }
    function pickLocal() {
      nativePick = startPick();
      const input = $('fl-firmware-file') as HTMLInputElement;
      input.value = ''; input.click();
    }
    function pickedLocal(event: Event) {
      const pending = nativePick;
      nativePick = undefined;
      if (!pending) return;
      try { pending.validate(); } catch (error) { options.error(String(error instanceof Error ? error.message : error)); return; }
      options.upload(event.currentTarget as HTMLInputElement, pending.accept);
    }
    function pickStore() {
      const {scope, accept} = startPick();
      options.store?.(item => { accept(requireFlashImageArtifact(item)); },
        {firmwareOnly:true, excludeId:scope.primary, serial:scope.serial});
    }
    function available(value: string) {
      return !value || (value.startsWith('table:') ? tables.includes(value.slice(6)) : packages.some(item => item.id === value));
    }
    function showFirmware() {
      if (!view) return;
      const {preparation, active, pending, workspace, observing, pickingImage, cancelling, companionNor, companionIssue, retryLocked} = view;
      const hidden = view.flow !== 'normal' || view.mode !== 'full' || !view.packaged || view.norOnly;
      const locked = hidden || pending || !workspace && (active || observing) && !pickingImage;
      const retry = !!preparation && !['queued','running','completed'].includes(preparation.state);
      const cancel = !!preparation?.id && ['queued','running'].includes(preparation.state);
      function select(event: Event) {
        const value = (event.currentTarget as HTMLSelectElement).value;
        if (locked || !available(value)) return;
        ++pickRevision;
        choice = value;
        if (choice.startsWith('table:')) options.selectTable();
        else options.select(packages.find(item => item.id === value));
      }
      firmwareField.hidden = hidden;
      render(h(Fragment, null,
        h('label', {htmlFor:'fl-firmware'}, tr('配套 Firmware（可选）')),
        h('div', {class:'fl-firmware-row'},
          h('select', {id:'fl-firmware', value:choice, disabled:locked, onChange:select,
            'aria-describedby':'fl-firmware-status', 'aria-invalid':!!companionIssue},
            h('option', {value:''}, tr(tables.length ? '仅刷系统盘' : '仅刷当前镜像')),
            tables.map(name => h('option', {key:'table:' + name, value:'table:' + name}, tr('当前 OS 包') + ' · ' + name)),
            packages.map(item => {
              const duplicate = sameFlashImage(view?.primary, item);
              return h('option', {key:item.id, value:item.id, disabled:duplicate, 'data-i18n-ignore':''},
                item.name + (duplicate ? ' · '+tr('与系统镜像相同') : ''));
            })),
          h('button', {id:'fl-firmware-local', type:'button', disabled:locked, onClick:() => { if (!locked) pickLocal(); }}, tr('上传配套固件包')),
          h('input', {id:'fl-firmware-file', type:'file', accept:'.tar.gz,.tgz,.tar,.zip', hidden:true,
            'aria-label':tr('上传配套固件包'), onChange:pickedLocal}),
          h('button', {id:'fl-firmware-choose', type:'button', disabled:locked || !options.store,
            onClick:() => { if (!locked && options.store) pickStore(); }}, tr('从镜像库选择')),
          h('button', {id:'fl-firmware-only', type:'button', hidden:hidden || !companionNor, disabled:locked || !companionNor,
            onClick:() => {
              const firmware = packages.find(item => item.id === choice);
              if (!locked && companionNor && firmware) options.firmwareOnly(firmware);
            }}, tr('仅刷配套固件'))),
        h('small', {id:'fl-firmware-status', role:'status','data-error':!!companionIssue},
          companionIssue ? tr(companionIssue) : firmwareStatus(choice, preparation, cancelling)),
        h('button', {id:'fl-firmware-cancel', type:'button', hidden:!cancel, disabled:cancelling,
          onClick:() => { if (cancel && !cancelling) options.cancel(choice); }}, tr('取消固件准备')),
        h('button', {id:'fl-firmware-retry', type:'button', hidden:!retry, disabled:retryLocked,
          onClick:() => { if (retry && !retryLocked) options.retry(choice); }}, tr('重试准备配套固件'))), firmwareField);
    }
    function show(next: View) {
      view = next;
      showFirmware();
      const {loaderSources, pending, active, selecting, mode, flow} = next;
      const choices = loaderSources.filter(id => Object.prototype.hasOwnProperty.call(loaders, id) && (id !== 'image' || !next.primary || next.packaged));
      if (!choices.includes(loader)) loader = choices[0] || '';
      const loaderLocked = pending || active || !choices.length;
      loaderField.hidden = !loaderSources.length || active;
      render(h(Fragment, null, tr('临时刷机加载器'), h('select', {id:'fl-loader-source', value:loader, disabled:loaderLocked, onChange:(event: Event) => {
        const value = (event.currentTarget as HTMLSelectElement).value;
        if (!loaderLocked && choices.includes(value)) { loader = value; options.loaderChanged(); }
      }}, Object.entries(loaders).map(([id, label]) => h('option', {key:id, value:id, disabled:!choices.includes(id)}, tr(label))))), loaderField);

      const ec = next.ec && (next.norOnly || choice && mode === 'full' || mode === 'partitions') ? next.ec : undefined;
      ecField.hidden = flow !== 'normal' || !ec;
      if (ec && next.ecSource && ecSource !== next.ecSource) { ecSource = next.ecSource; ecChecked = true; }
      const ecLocked = pending || active && !selecting;
      render(h(Fragment, null, h('input', {id:'fl-write-ec', type:'checkbox', checked:ecChecked, disabled:ecLocked, 'data-source':ecSource,
        onChange:(event: Event) => {
          if (ecField.hidden || ecLocked) return;
          ecChecked = (event.currentTarget as HTMLInputElement).checked; options.ecChanged();
        }}), h('span', {id:'fl-ec-label'}, tr('更新 EC 固件') + (ec?.version_text ? ' · ' + ec.version_text : ''))), ecField);

      const limited = mode === 'partitions' && next.k1NorUnavailable && (next.norOnly || /^(opensbi|fw_dynamic)(?:[._-][^/]+)?\.itb$/i.test(next.primary?.name || ''));
      const note = $('fl-firmware-only-note');
      note.hidden = !next.norOnly && !limited;
      render(tr(limited ? '当前 K1 刷机加载器不支持读取 NOR 或只替换其中一个分区。' : '本次只预览和写入 NOR 固件。'), note);
      return limited;
    }
    return {
      accepts, show,
      get choice() { return choice; },
      get table() { return choice.startsWith('table:') ? choice.slice(6) : ''; },
      get loader() { return loader; },
      get ecChecked() { return ecChecked; },
      get skipEC() { return ecField.hidden ? undefined : !ecChecked; },
      restoreLoader(value: string) { loader = value; },
      intent(mode: Mode, includeLoader = false) {
        const fields: {loader_source?: string; firmware_table?: string; firmware_artifact_id?: string; skip_ec?: boolean} = {};
        if (includeLoader && !loaderField.hidden && loader) fields.loader_source = loader;
        if (!ecField.hidden && !ecChecked) fields.skip_ec = true;
        if (mode === 'full' && choice) {
          if (choice.startsWith('table:')) fields.firmware_table = choice.slice(6);
          else fields.firmware_artifact_id = choice;
        }
        return fields;
      },
      sources(primary: string, files: Artifact[], catalogue: FlashFirmwareTable[], selected = choice) {
        packages = files.filter(item => item.id !== primary && accepts(item.name));
        tables = catalogue.some(table => table.format === 'gpt' && table.name === 'partition_universal.json')
          ? catalogue.filter(table => table.format === 'mtd' && table.name !== 'partition_flash.json'
            && table.partitions?.some(part => part.name === 'bootinfo' && part.payload === 'factory/bootinfo_spinor.bin')
            && table.partitions.every(part => part.available !== false)).map(table => table.name) : [];
        const value = selected && available(selected) ? selected : '';
        if (value !== choice) ++pickRevision;
        choice = value; showFirmware();
      },
    };
  }
  return {mountFirmwareInputs};
})(window);
