/* Native file and text inputs keep their drafts while the workspace polls tasks and USB. */
(function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  type Mode = 'normal' | 'fast' | 'ram';
  type Verify = 'none' | 'if-supported' | 'required';
  interface Options {
    byId(id: string): HTMLElement; upload(input: HTMLInputElement): void; store(local: boolean): void;
    directory(): void; download(automatic: boolean): void; cancelDownload(): void; clear(): void;
    writeOption(verify: boolean): void;
  }
  interface View {
    flow: Mode; source?: string; sourceLocked: boolean; directoryLocked: boolean; uploading: boolean;
    retry: boolean; downloading: boolean; cancelPending: boolean; clearable: boolean; clearLocked: boolean;
    verifyLocked: boolean; resetLocked: boolean; requiredSupported: boolean; verifyTitle: string;
  }
  interface Props {view: View; options: Options}
  function SourceMenu({view, options, urlOpen, toggle}: Props & {urlOpen: boolean; toggle(): void}) {
    const locked = view.sourceLocked, upload = tr('上传镜像文件');
    return h(Fragment, null,
      h('button', {id:'fl-local', type:'button', disabled:locked, onClick:() => { if (!locked) options.byId('fl-files').click(); }}, upload),
      h('input', {id:'fl-files', type:'file', multiple:view.flow === 'normal', accept:view.flow === 'ram' ? '.tar.gz,.tgz,.tar,.zip' : '',
        hidden:true, disabled:locked, 'aria-label':upload, onChange:(e: Event) => { if (!locked) options.upload(e.currentTarget as HTMLInputElement); }}),
      h('button', {id:'fl-store', type:'button', disabled:locked, onClick:() => { if (!locked) options.store(false); }}, tr('镜像商店')),
      h('button', {id:'fl-cache', type:'button', disabled:locked, onClick:() => { if (!locked) options.store(true); }}, tr('已下载')),
      h('details', {id:'fl-other-sources', class:'fl-details fl-more'}, h('summary', null, tr('更多来源')),
        h('div', {class:'fl-source-actions'},
          h('button', {id:'fl-directory', type:'button', disabled:view.directoryLocked,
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
  const verifyChoices: Record<Verify, string> = {none:'关闭', 'if-supported':'能力支持时校验', required:'必须通过'};
  function WriteOptions({view, options}: Props) {
    return h(Fragment, null,
      h('label', null, tr('回读校验') + ' ', h('select', {id:'fl-verify', disabled:view.verifyLocked, title:tr(view.verifyTitle),
        onChange:() => { if (!view.verifyLocked) options.writeOption(true); }},
      (Object.keys(verifyChoices) as Verify[]).map(value => h('option', {key:value, value, disabled:value === 'required' && !view.requiredSupported}, tr(verifyChoices[value]))))),
      h('label', null, h('input', {id:'fl-reset-after', type:'checkbox', disabled:view.resetLocked,
        onChange:() => { if (!view.resetLocked) options.writeOption(false); }}), tr('刷完自动复位')));
  }
  function mountImageInputs(options: Options) {
    const $ = options.byId, menu = $('fl-local').parentNode as HTMLElement, panel = $('fl-url-panel');
    const summary = $('fl-source-summary').parentNode as HTMLElement, confirmation = $('fl-confirm-options');
    const field = (id: string) => $(id) as HTMLInputElement;
    let urlOpen = !panel.hidden;
    let view: View = {flow:'normal', sourceLocked:true, directoryLocked:true, uploading:false, retry:false, downloading:false,
      cancelPending:false, clearable:false, clearLocked:true, verifyLocked:true, resetLocked:true, requiredSupported:true, verifyTitle:''};
    for (const host of [menu, panel, summary, confirmation]) host.textContent = '';
    function paintMenu() {
      panel.hidden = !urlOpen;
      render(h(SourceMenu, {view, options, urlOpen, toggle:() => {
        urlOpen = !urlOpen; paintMenu();
        if (urlOpen) field('fl-url').focus();
      }}), menu);
    }
    function show(next: View) {
      view = next;
      paintMenu();
      render(h(DownloadFields, {view, options}), panel);
      render(h(SourceSelection, {view, options}), summary);
      render(h(WriteOptions, {view, options}), confirmation);
    }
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
    function applyWrite(verify?: Verify, resetAfter?: boolean) {
      if (verify !== undefined) ($('fl-verify') as HTMLSelectElement).value = verify;
      if (resetAfter !== undefined) field('fl-reset-after').checked = resetAfter;
    }
    return {show, reset, downloadDraft, restoreDownload, applyWrite, showConfirmation:(visible: boolean) => { confirmation.hidden = !visible; }};
  }
  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {mountImageInputs});
})(window);
