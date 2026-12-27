import type {imageStore as imageStoreModule} from '../../image-store';
import type {FlashFirmwareArtifact} from './firmware-inputs';
import type {FlashImagePreparationJob} from './image-preparation';
import type {FlashWorkspaceFlow} from './workspace';

/* Native file and text inputs keep their drafts while the workspace polls tasks and USB. */
export interface FlashImageInputView {
  flow: FlashWorkspaceFlow; cardMode?: FlashCardMode; source?: string; sourceLocked: boolean; directoryLocked: boolean; directoryHidden?: boolean; uploading: boolean;
  retry: boolean; downloading: boolean; cancelPending: boolean; clearable: boolean; clearLocked: boolean;
  verifyLocked: boolean; resetLocked: boolean; requiredSupported: boolean; verifyTitle: string;
  artifactLocked: boolean; workspaceVisible: boolean; workspaceLocked: boolean;
  modeLocked: boolean; allWriteModes: boolean;
}
export type FlashImageMode = 'full' | 'partitions';
export type FlashImageStoreOpen = ReturnType<typeof imageStoreModule.create>['open'];
export interface FlashImageArtifact extends FlashFirmwareArtifact {
  size?: number; directory_bytes?: number; sha256?: string; state?: string; serial?: string;
  firmware?: FlashImageArtifact | null; preparation_task?: FlashImagePreparationJob;
}

// Catalogue entries have a URL. Only a staged image with an ID may enter a write draft.
export const requireFlashImageArtifact = (item: {id?: string; name?: string}): FlashImageArtifact => {
  if (!item.id || !item.name) {
    const message = '镜像尚未准备好';
    throw new Error(window.DeckLabI18n?.translate(message) ?? message);
  }
  return {...item, id:item.id, name:item.name};
};

export type FlashImageVerification = 'none' | 'if-supported' | 'required';
interface FlashImageWriteDefaults {verify: FlashImageVerification; reset_after: boolean}

export const {mountImageInputs} = (function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  type Verify = FlashImageVerification;
  interface Artifact {id?: string; artifact_id?: string; name: string; size?: number}
  interface ImageModel {name: string; families?: string[]}
  interface Options {
    byId(id: string): HTMLElement; upload(input: HTMLInputElement): void; store(local: boolean): void;
    directory(): void; download(automatic: boolean): void; cancelDownload(): void; clear(): void;
    writeOption(verify: boolean): void; writeMode(): void; format(size?: number): string;
    select(artifactId: string): void; openWorkspace(): void;
  }
  type View = FlashImageInputView;
  interface Props {view: View; options: Options}
  function SourceMenu({view, options, urlOpen, toggle}: Props & {urlOpen: boolean; toggle(): void}) {
    const locked = view.sourceLocked, upload = tr('上传镜像文件');
    return h(Fragment, null,
      h('button', {id:'fl-local', type:'button', disabled:locked, onClick:() => { if (!locked) options.byId('fl-files').click(); }}, upload),
      h('input', {id:'fl-files', type:'file', multiple:view.flow === 'normal' && !view.cardMode, accept:view.flow === 'ram' ? '.tar.gz,.tgz,.tar,.zip' : '',
        hidden:true, disabled:locked, 'aria-label':upload, onChange:(e: Event) => { if (!locked) options.upload(e.currentTarget as HTMLInputElement); }}),
      h('button', {id:'fl-store', type:'button', disabled:locked, onClick:() => { if (!locked) options.store(false); }}, tr('镜像商店')),
      h('button', {id:'fl-cache', type:'button', disabled:locked, onClick:() => { if (!locked) options.store(true); }}, tr('已下载')),
      h('details', {id:'fl-other-sources', class:'fl-details fl-more'}, h('summary', null, tr('更多来源')),
        h('div', {class:'fl-source-actions'},
          h('button', {id:'fl-directory', type:'button', disabled:view.directoryLocked, hidden:view.directoryHidden,
            onClick:() => { if (!view.directoryLocked) options.directory(); }}, tr('从控制机导入')),
          h('button', {id:'fl-url-toggle', type:'button', disabled:locked, 'aria-controls':'fl-url-panel',
            'aria-expanded':String(urlOpen), onClick:() => { if (!locked) toggle(); }}, tr('从 URL 下载到控制机')))));
  }
  function DownloadFields({view, options}: Props) {
    const disabled = view.sourceLocked || view.uploading;
    function submit(e: KeyboardEvent) {
      if (e.isComposing || e.key !== 'Enter' || disabled) return;
      e.preventDefault(); options.download(true);
    }
    function paste(e: ClipboardEvent) {
      const value = e.clipboardData?.getData('text');
      if (!value || disabled) return;
      e.preventDefault();
      (e.currentTarget as HTMLInputElement).value = value.trim();
      options.download(true);
    }
    return h(Fragment, null,
      h('label', {class:'ft-field'}, tr('镜像 URL'),
        h('input', {id:'fl-url', type:'url', placeholder:tr('粘贴链接即下载，手动输入后按回车'), spellcheck:false, disabled,
          onPaste:paste, onKeyDown:submit, onChange:(e: Event) => {
            if (!disabled && (e.currentTarget as HTMLInputElement).value.trim()) options.download(true);
          }})),
      h('details', {class:'fl-details'}, h('summary', null, tr('校验 SHA-256（可选，请先填写）')),
        h('label', {class:'ft-field'}, tr('预期 SHA-256（可选）'),
          h('input', {id:'fl-url-sha256', type:'text', maxLength:64, spellcheck:false, disabled}))),
      h('button', {id:'fl-download', type:'button', hidden:!view.retry, disabled,
        onClick:() => { if (!disabled) options.download(false); }}, tr('重试下载')));
  }
  function SourceSelection({view, options}: Props) {
    return h(Fragment, null,
      h('span', {id:'fl-source-summary', role:'status', 'data-i18n-ignore':view.source ? '' : undefined}, view.source || tr('尚未选择镜像')),
      h('button', {id:'fl-download-cancel', type:'button', hidden:!view.downloading, disabled:view.cancelPending,
        onClick:() => { if (view.downloading && !view.cancelPending) options.cancelDownload(); }}, tr('取消镜像下载')),
      h('button', {id:'fl-source-clear', type:'button', hidden:!view.clearable, disabled:view.clearLocked,
        onClick:() => { if (view.clearable && !view.clearLocked) options.clear(); }}, tr('清除选择')));
  }
  function ImageOptions({artifacts, format}: {artifacts: Map<string, Artifact>; format: Options['format']}) {
    return h(Fragment, null, h('option', {value:''}, tr('选择已准备镜像')),
      [...artifacts].map(([id, artifact]) =>
        h('option', {key:id, value:id, 'data-i18n-ignore':''}, artifact.name + ' · ' + format(artifact.size))));
  }
  const verifyChoices: Record<Verify, string> = {none:'关闭', 'if-supported':'能力支持时校验', required:'必须通过'};
  const verifySupported = (value: unknown): value is Verify => typeof value === 'string'
    && Object.prototype.hasOwnProperty.call(verifyChoices, value);
  const writeDefaultsKey = 'decklab.flash-options.v1';
  function WriteOptions({view, verify, resetAfter, changeVerify, changeReset}: {
    view: View; verify: Verify | ''; resetAfter: boolean;
    changeVerify(value: string): void; changeReset(value: boolean): void;
  }) {
    return h(Fragment, null,
      h('label', null, tr('回读校验') + ' ', h('select', {id:'fl-verify', value:verify, disabled:view.verifyLocked, title:tr(view.verifyTitle),
        onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
          if (!view.verifyLocked) changeVerify(event.currentTarget.value);
        }},
      (Object.keys(verifyChoices) as Verify[]).map(value => h('option',
        {key:value, value, disabled:value === 'required' && !view.requiredSupported},
        value === 'none' && browser.DeckLabI18n?.locale === 'en' ? 'Off' : tr(verifyChoices[value]))))),
      h('label', {hidden:!!view.cardMode}, h('input', {id:'fl-reset-after', type:'checkbox', checked:resetAfter, disabled:view.resetLocked,
        onChange:event => { if (!view.resetLocked) changeReset(event.currentTarget.checked); }}), tr('刷完自动复位')));
  }
  const writeModes = {full:'整包刷写', partitions:'指定分区'};
  function WriteMode({value, permitted, disabled, change}: {
    value: string; permitted: readonly string[]; disabled: boolean; change(): void;
  }) {
    return h(Fragment, null, tr('刷写方式'),
      h('select', {id:'fl-mode', value, disabled, onChange:change}, Object.entries(writeModes).map(([mode, label]) =>
        h('option', {key:mode, value:mode, disabled:!permitted.includes(mode)}, tr(label)))));
  }
  function mountImageInputs(options: Options) {
    const $ = options.byId, panel = $('fl-url-panel'), confirmation = $('fl-confirm-options');
    const menu = $('fl-source-menu') || $('fl-local').parentElement!;
    const summary = $('fl-source-selection') || $('fl-source-summary').parentElement!;
    const modeHost = $('fl-mode-field') || $('fl-mode').parentElement!;
    const modeField = () => $('fl-mode') as HTMLSelectElement;
    const artifact = $('fl-artifact') as HTMLSelectElement, warning = $('fl-chip-warning');
    const defaults: FlashImageWriteDefaults = {verify:'none', reset_after:true};
    let verify: Verify | '' = defaults.verify, resetAfter = false;
    const workspace = $('fl-workspace-action') || adoptWorkspaceAction();
    const field = (id: string) => $(id) as HTMLInputElement;
    let urlOpen = !panel.hidden;
    let selected = '', permittedModes: readonly string[] = Object.keys(writeModes);
    let choices = new Map<string, Artifact>();
    let view: View = {flow:'normal', sourceLocked:true, directoryLocked:true, uploading:false, retry:false, downloading:false,
      cancelPending:false, clearable:false, clearLocked:true, verifyLocked:true, resetLocked:true, requiredSupported:true, verifyTitle:'',
      artifactLocked:true, workspaceVisible:false, workspaceLocked:true, modeLocked:false, allWriteModes:false};

    function adoptWorkspaceAction() {
      const original = $('fl-workspace'), host = document.createElement('span');
      host.style.display = 'contents';
      original.parentNode!.insertBefore(host, original);
      original.remove();
      return host;
    }
    for (const host of [menu, panel, summary, confirmation, modeHost]) host.textContent = '';
    artifact.textContent = '';
    // Keep the existing native field for installed page shells and their integration hooks.
    // The typed selection is the source of the image bound to the preview and its receipts.
    artifact.addEventListener('change', () => {
      selected = choices.has(artifact.value) ? artifact.value : '';
      artifact.value = selected;
      options.select(selected);
    });
    function setArtifacts(available: Artifact[], preferred = '') {
      choices = new Map();
      for (const item of available) {
        const id = item?.id || item?.artifact_id;
        if (id && !choices.has(id)) choices.set(id, item);
      }
      selected = choices.has(preferred) ? preferred : '';
      render(h(ImageOptions, {artifacts:choices, format:options.format}), artifact);
      artifact.value = selected;
    }
    function showCompatibility(chip: string | undefined, items: ImageModel[]) {
      const mismatched = chip === 'k1' || chip === 'k3' ? items.filter(item => {
        if (item.families?.length) return !item.families.includes(chip);
        const declared = /^Debian-[0-9]+-[a-z0-9]+-(K[13])(?:-v[a-z0-9.]+)?(?:-[0-9]{8,14})?\.(?:tar\.gz|tgz|zip)$/i.exec(item.name);
        return declared && declared[1].toLowerCase() !== chip;
      }) : [];
      warning.hidden = !mismatched.length;
      render(mismatched.length ? h('span', {'data-i18n-ignore':''}, tr('设备型号') + ' ' + chip?.toUpperCase() + ' · '
        + tr('请更换型号不匹配的镜像') + '：' + mismatched.map(item => item.name).join('、')) : null, warning);
      return !mismatched.length;
    }
    function paintMenu() {
      panel.hidden = !urlOpen;
      render(h(SourceMenu, {view, options, urlOpen, toggle:() => {
        urlOpen = !urlOpen; paintMenu();
        if (urlOpen) field('fl-url').focus();
      }}), menu);
    }
    function paintMode(value: string) {
      render(h(WriteMode, {value, permitted:view.allWriteModes ? Object.keys(writeModes) : permittedModes,
        disabled:view.modeLocked, change:options.writeMode}), modeHost);
    }
    function loadWriteDefaults(legacy?: object): Readonly<FlashImageWriteDefaults> {
      let preference: unknown = legacy;
      try {
        const saved = browser.localStorage?.getItem(writeDefaultsKey);
        if (saved) preference = JSON.parse(saved);
      } catch { /* Retain defaults or the older draft when storage is unavailable. */ }
      if (preference && typeof preference === 'object') {
        if ('verify' in preference && verifySupported(preference.verify)) defaults.verify = preference.verify;
        if ('reset_after' in preference && typeof preference.reset_after === 'boolean') defaults.reset_after = preference.reset_after;
      }
      applyWrite(defaults.verify);
      return defaults;
    }
    function saveWriteDefaults(verifyChanged: boolean) {
      try { browser.localStorage?.setItem(writeDefaultsKey, JSON.stringify(defaults)); } catch { /* Keep the in-page defaults. */ }
      options.writeOption(verifyChanged);
    }
    function changeVerify(value: string) {
      if (!verifySupported(value)) return;
      verify = value;
      // Card previews are independent of the saved board flash preferences.
      if (view.cardMode) {
        options.writeOption(true);
        return;
      }
      defaults.verify = value;
      saveWriteDefaults(true);
    }
    function changeReset(value: boolean) {
      resetAfter = defaults.reset_after = value;
      saveWriteDefaults(false);
    }
    function paintWrite() {
      render(h(WriteOptions, {view, verify, resetAfter, changeVerify, changeReset}), confirmation);
    }
    function show(next: View) {
      view = next;
      paintMenu();
      render(h(DownloadFields, {view, options}), panel);
      render(h(SourceSelection, {view, options}), summary);
      paintWrite();
      paintMode(modeField().value);
      artifact.disabled = view.artifactLocked;
      render(h('button', {id:'fl-workspace', type:'button', hidden:!view.workspaceVisible, disabled:view.workspaceLocked,
        onClick:() => { if (view.workspaceVisible && !view.workspaceLocked) options.openWorkspace(); }}, tr('打开工作目录')), workspace);
    }
    setArtifacts([]);
    paintMode('full');
    show(view);
    function reset() {
      field('fl-files').value = ''; field('fl-url').value = ''; field('fl-url-sha256').value = '';
      ($('fl-other-sources') as HTMLDetailsElement).open = false;
      urlOpen = false; paintMenu();
    }
    function downloadDraft() {
      return {url:field('fl-url').value.trim(), sha256:field('fl-url-sha256').value.trim().toLowerCase()};
    }
    function restoreDownload(url: string, digest?: string) {
      field('fl-url').value = url; field('fl-url-sha256').value = digest || '';
      ($('fl-other-sources') as HTMLDetailsElement).open = true;
      urlOpen = true; paintMenu();
    }
    function applyWrite(policy?: string, reset?: boolean) {
      if (policy !== undefined) verify = verifySupported(policy) ? policy : '';
      if (reset !== undefined) resetAfter = reset;
      paintWrite();
    }
    return {show, reset, downloadDraft, restoreDownload, applyWrite, loadWriteDefaults, setArtifacts, showCompatibility,
      get verify() { return verify; }, get resetAfter() { return resetAfter; },
      get artifactId() { return selected; }, showConfirmation:(visible: boolean) => { confirmation.hidden = !visible; },
      // A missing or old field value must not widen the draft to whole-package writing.
      mode:(): FlashImageMode => modeField().value === 'full' ? 'full' : 'partitions',
      setMode(value: string) { modeField().value = value; },
      setWriteModes(permitted: readonly string[], value: string) { permittedModes = permitted; paintMode(value); },
      focusMode:() => modeField().focus()};
  }
  return {mountImageInputs};
})(window);
