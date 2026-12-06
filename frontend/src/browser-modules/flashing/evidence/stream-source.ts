import type {FlashImageStoreOpen} from './image-inputs';

/* Image and media choices for URL flashing; the workspace owns the target generation and submission. */
export interface FlashStreamSourceView {
  locked: boolean; chipKnown: boolean; diskSupported: boolean;
}

export const deckLabFlashStreamSource = (function (browser: Window) {
  'use strict';

  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  const archiveHint = '当前刷机工具仅支持从 TAR 包写入系统盘。请调整选择或打开普通刷机。';
  interface Options {
    byId(id: string): HTMLElement;
    extended(): boolean;
    pickScope(): {current(): boolean; chip?: string} | undefined;
    openStore?: FlashImageStoreOpen;
    change(): void;
  }
  type View = FlashStreamSourceView;

  function validURL(value: string) {
    if (value.length > 8192 || /[\s\\]/.test(value) || !/^https?:\/\//i.test(value)) return false;
    try {
      const parsed = new URL(value);
      return !parsed.username && !parsed.password && !parsed.hash && /\.(?:tar\.gz|tgz|tar|zip)$/i.test(parsed.pathname);
    } catch (_) { return false; }
  }
  function firmwareURL(value: string) {
    return validURL(value) && /\/Debian-[0-9]+-Firmware-K[13](?=[.-])/i.test(new URL(value).pathname);
  }
  interface Draft {url: string; system: boolean; nor: boolean; verify: boolean}
  type Check = 'system' | 'nor' | 'verify';
  const emptyDraft = (): Draft => ({url:'', system:true, nor:false, verify:false});
  interface Controls {
    draft: Draft; extended: boolean; locked: boolean; catalogue: boolean; hint: string;
    changeCheck(field: Check, value: boolean): void;
    changeURL(value: string): void; pick(): void;
  }
  function DraftControls(props: Controls) {
    const {draft, locked, extended} = props;
    const inputURL = (event: import('preact').TargetedEvent<HTMLInputElement>) => props.changeURL(event.currentTarget.value);
    const checkbox = (field: Check, id: string, hidden = false) => {
      const change = (event: import('preact').TargetedEvent<HTMLInputElement>) => props.changeCheck(field, event.currentTarget.checked);
      return h('input', {id, type:'checkbox', checked:draft[field], disabled:locked || hidden, onInput:change, onChange:change});
    };
    const hideNOR = !extended && !draft.nor, hideVerify = !extended && !draft.verify;
    return h(Fragment, null,
      h('div', {class:'fl-discovery'},
        h('label', {class:'ft-field'}, '镜像包 URL', h('input', {id:'fl-fast-url', type:'url', value:draft.url, spellcheck:false,
          placeholder:'https://…/Debian-13-GNOME-K3-….tar.gz', disabled:locked, onInput:inputURL, onChange:inputURL})),
        h('button', {id:'fl-fast-store', type:'button', disabled:locked || !props.catalogue, onClick:props.pick}, '镜像商店')),
      h('div', {class:'ft-actions', role:'group', 'aria-label':'写入介质'},
        h('label', {class:'ft-check'}, checkbox('system', 'fl-fast-system'),
          h('span', {id:'fl-fast-system-label'}, extended ? '系统盘和启动区' : '系统盘')),
        h('label', {id:'fl-fast-nor-field', class:'ft-check', hidden:hideNOR}, checkbox('nor', 'fl-fast-nor', hideNOR), 'NOR 启动固件')),
      h('p', {id:'fl-fast-media-hint', class:'fl-hint', role:'status'}, props.hint),
      h('label', {id:'fl-fast-checksum-field', class:'ft-check', hidden:hideVerify},
        checkbox('verify', 'fl-fast-verify-archive', hideVerify), '核对镜像源的整包摘要（写入后完成校验）'));
  }

  function mountStreamSource(options: Options) {
    const host = options.byId('fl-fast');
    let draft = emptyDraft(), view: View | undefined;
    let previousURL = '', previousFirmware = false, selectedFirmwareURL = '';
    let painted: Controls | null = null;

    function supports(value: string) {
      return validURL(value) && (options.extended() || (!new URL(value).pathname.toLowerCase().endsWith('.zip') && !firmwareURL(value)));
    }
    function values() {
      const media: FlashStreamMedium[] = [];
      if (draft.system) media.push('system');
      if (draft.nor) media.push('nor');
      return {url:draft.url.trim(), media, verify_archive:draft.verify};
    }
    function limitation(diskSupported: boolean, draft = values()) {
      if (options.extended()) return '';
      if ((validURL(draft.url) && !supports(draft.url)) || draft.media.includes('nor') || draft.verify_archive) return archiveHint;
      return diskSupported ? '' : '当前刷机工具不支持所选磁盘槽位，请重新选择。';
    }
    function setURL(value: string) {
      draft = {...draft, url:value};
      const url = value.trim();
      if (url === previousURL || !validURL(url)) return;
      const firmware = firmwareURL(url) || selectedFirmwareURL === url;
      if (options.extended() && (firmware || previousFirmware)) draft = {...draft, system:!firmware, nor:firmware};
      previousURL = url;
      previousFirmware = firmware;
    }
    function changeURL(value: string) {
      if (view?.locked || value === draft.url) return;
      setURL(value);
      options.change();
    }
    function changeCheck(field: Check, value: boolean) {
      if (view?.locked || (field !== 'system' && !options.extended() && !draft[field]) || value === draft[field]) return;
      draft = {...draft, [field]:value};
      options.change();
    }
    function pick() {
      if (!options.openStore || view?.locked) return;
      const scope = options.pickScope();
      if (!scope) return;
      options.openStore(item => {
        if (!scope.current() || view?.locked)
          throw new Error(tr('当前设备或任务状态已变化，请重新选择。'));
        if (!item.url || !supports(item.url) || item.norFirmware && !options.extended())
          throw new Error(tr('请选择支持 URL 极速刷机的镜像包。'));
        selectedFirmwareURL = item.norFirmware ? item.url : '';
        if (item.norFirmware) {
          draft = {...draft, system:false, nor:true};
          previousFirmware = true;
        }
        setURL(item.url);
        options.change();
      }, {streamURL:supports, streamFirmware:options.extended(), chip:scope.chip === 'k1' || scope.chip === 'k3' ? scope.chip : undefined});
    }
    function show(next: View) {
      view = next;
      const extended = options.extended(), current = values(), reason = limitation(next.diskSupported, current);
      const hint = extended ? '系统盘和 NOR 都从当前 URL 的包读取分区表与载荷。可用固件包单刷 NOR，或用混合包同时写入两种介质。'
        : reason || (next.chipKnown ? '当前刷机工具支持从 TAR 包写入系统盘。' : '选择目标板后可查看支持的镜像和写入介质。');
      if (!painted || painted.draft !== draft || painted.locked !== next.locked || painted.extended !== extended || painted.hint !== hint) {
        painted = {draft, locked:next.locked, extended, catalogue:!!options.openStore, hint, changeCheck, changeURL, pick};
        render(h(DraftControls, painted), host);
      }
      return {system:draft.system, ready:current.media.length > 0 && validURL(current.url) && !reason};
    }
    function reset() {
      previousURL = selectedFirmwareURL = '';
      previousFirmware = false;
      draft = emptyDraft();
      if (view) show(view);
    }
    function restoreURL(url: string) {
      if (!draft.url && validURL(url)) {
        setURL(url);
        if (view) show(view);
      }
    }
    function restorePreparation(source: Pick<FlashStreamPreparationReceipt, 'source_url' | 'media' | 'verify_archive'>) {
      draft = {url:source.source_url, system:source.media.includes('system'), nor:source.media.includes('nor'), verify:source.verify_archive};
      if (view) show(view);
    }
    return {show, reset, restoreURL, restorePreparation, values, limitation, validURL};
  }
  return {mountStreamSource};
})(window);
