/* Image and media choices for URL flashing; the workspace owns the target generation and submission. */
interface FlashStreamSourceView {
  locked: boolean; chipKnown: boolean; diskSupported: boolean;
}

(function (browser: Window) {
  'use strict';

  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  const archiveHint = '当前刷机工具仅支持从 TAR 包写入系统盘。请调整选择或打开普通刷机。';
  type Medium = 'system' | 'nor';
  interface Image {url?: string; norFirmware?: boolean}
  interface Catalogue {
    streamURL(url: string): boolean;
    streamFirmware: boolean;
    chip?: string;
  }
  interface Options {
    byId(id: string): HTMLElement;
    extended(): boolean;
    pickScope(): {current(): boolean; chip?: string} | undefined;
    openStore?: (choose: (image: Image) => void, configuration: Catalogue) => void;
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
  interface Controls {
    extended: boolean; locked: boolean; catalogue: boolean; nor: boolean; verify: boolean; hint: string;
    change(): void; inputURL(): void; pick(): void;
  }
  function DraftControls(props: Controls) {
    return h(Fragment, null,
      h('div', {class:'fl-discovery'},
        h('label', {class:'ft-field'}, '镜像包 URL', h('input', {id:'fl-fast-url', type:'url', spellcheck:false,
          placeholder:'https://…/Debian-13-GNOME-K3-….tar.gz', disabled:props.locked, onInput:props.inputURL, onChange:props.inputURL})),
        h('button', {id:'fl-fast-store', type:'button', disabled:props.locked || !props.catalogue, onClick:props.pick}, '镜像商店')),
      h('div', {class:'ft-actions', role:'group', 'aria-label':'写入介质'},
        h('label', {class:'ft-check'}, h('input', {id:'fl-fast-system', type:'checkbox', disabled:props.locked,
          onInput:props.change, onChange:props.change}), h('span', {id:'fl-fast-system-label'}, props.extended ? '系统盘和启动区' : '系统盘')),
        h('label', {id:'fl-fast-nor-field', class:'ft-check', hidden:!props.extended && !props.nor},
          h('input', {id:'fl-fast-nor', type:'checkbox', disabled:props.locked || !props.extended && !props.nor,
            onInput:props.change, onChange:props.change}), 'NOR 启动固件')),
      h('p', {id:'fl-fast-media-hint', class:'fl-hint', role:'status'}, props.hint),
      h('label', {id:'fl-fast-checksum-field', class:'ft-check', hidden:!props.extended && !props.verify},
        h('input', {id:'fl-fast-verify-archive', type:'checkbox', disabled:props.locked || !props.extended && !props.verify,
          onInput:props.change, onChange:props.change}), '核对镜像源的整包摘要（写入后完成校验）'));
  }

  function mountStreamSource(options: Options) {
    const $ = options.byId, host = $('fl-fast');
    const field = (id: string) => $(id) as HTMLInputElement;
    let previousURL = '', previousFirmware = false, selectedFirmwareURL = '';
    let painted: Controls | null = null;

    function supports(value: string) {
      return validURL(value) && (options.extended() || (!new URL(value).pathname.toLowerCase().endsWith('.zip') && !firmwareURL(value)));
    }
    function values() {
      const media: Medium[] = [];
      if (field('fl-fast-system').checked) media.push('system');
      if (field('fl-fast-nor').checked) media.push('nor');
      return {url:field('fl-fast-url').value.trim(), media, verify_archive:field('fl-fast-verify-archive').checked};
    }
    function limitation(diskSupported: boolean, draft = values()) {
      if (options.extended()) return '';
      if ((validURL(draft.url) && !supports(draft.url)) || draft.media.includes('nor') || draft.verify_archive) return archiveHint;
      return diskSupported ? '' : '当前刷机工具不支持所选磁盘槽位，请重新选择。';
    }
    function mediaDefaults() {
      const url = field('fl-fast-url').value.trim();
      if (url === previousURL || !validURL(url)) return;
      const firmware = firmwareURL(url) || selectedFirmwareURL === url;
      if (options.extended() && (firmware || previousFirmware)) {
        field('fl-fast-system').checked = !firmware;
        field('fl-fast-nor').checked = firmware;
      }
      previousURL = url;
      previousFirmware = firmware;
    }
    function inputURL() { mediaDefaults(); options.change(); }
    function pick() {
      if (!options.openStore || ($('fl-fast-store') as HTMLButtonElement).disabled) return;
      const scope = options.pickScope();
      if (!scope) return;
      options.openStore(item => {
        if (!scope.current() || ($('fl-fast-store') as HTMLButtonElement).disabled)
          throw new Error(tr('当前设备或任务状态已变化，请重新选择。'));
        if (!item.url || !supports(item.url) || item.norFirmware && !options.extended())
          throw new Error(tr('请选择支持 URL 极速刷机的镜像包。'));
        selectedFirmwareURL = item.norFirmware ? item.url : '';
        if (item.norFirmware) {
          field('fl-fast-system').checked = false;
          field('fl-fast-nor').checked = true;
          previousFirmware = true;
        }
        field('fl-fast-url').value = item.url;
        inputURL();
      }, {streamURL:supports, streamFirmware:options.extended(), chip:scope.chip});
    }
    function show(view: View) {
      const extended = options.extended(), draft = values(), reason = limitation(view.diskSupported, draft);
      const hint = extended ? '系统盘和 NOR 都从当前 URL 的包读取分区表与载荷。可用固件包单刷 NOR，或用混合包同时写入两种介质。'
        : reason || (view.chipKnown ? '当前刷机工具支持从 TAR 包写入系统盘。' : '选择目标板后可查看支持的镜像和写入介质。');
      const nor = draft.media.includes('nor');
      if (!painted || painted.locked !== view.locked || painted.extended !== extended || painted.hint !== hint
          || painted.nor !== nor || painted.verify !== draft.verify_archive) {
        painted = {locked:view.locked, extended, catalogue:!!options.openStore, hint, verify:draft.verify_archive,
          nor, change:options.change, inputURL, pick};
        render(h(DraftControls, painted), host);
      }
      return {system:draft.media.includes('system'), ready:draft.media.length > 0 && validURL(draft.url) && !reason};
    }
    function reset() {
      previousURL = selectedFirmwareURL = '';
      previousFirmware = false;
      field('fl-fast-url').value = '';
      field('fl-fast-system').checked = true;
      field('fl-fast-nor').checked = field('fl-fast-verify-archive').checked = false;
    }
    function restoreURL(url: string) {
      if (!field('fl-fast-url').value && validURL(url)) {
        field('fl-fast-url').value = url;
        mediaDefaults();
      }
    }
    function restorePreparation(source: {source_url: string; media: string[]; verify_archive: boolean}) {
      field('fl-fast-url').value = source.source_url;
      field('fl-fast-system').checked = source.media.includes('system');
      field('fl-fast-nor').checked = source.media.includes('nor');
      field('fl-fast-verify-archive').checked = source.verify_archive;
    }
    return {show, reset, restoreURL, restorePreparation, values, limitation, validURL};
  }
  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {mountStreamSource});
})(window);
