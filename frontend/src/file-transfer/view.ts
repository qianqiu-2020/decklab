// Present the transfer form without starting tasks or choosing board connections.
namespace deckLabTransferView {
  export interface DownloadLink {name: string; href: string}
  export type TransferMode = 'upload' | 'download' | 'copy';
  export interface TransferDraft {
    mode: TransferMode;
    channel: string;
    destinationKey: string;
    destinationChannel: string;
    source: string;
    target: string;
    overwrite: boolean;
    file?: File;
  }
  type PointerInput = import('preact').TargetedPointerEvent<HTMLElement>;
  type Selection = import('preact').TargetedEvent<HTMLSelectElement>;

  interface BoardLabel {key: string; serial?: string}
  interface DialogProps {
    draft: TransferDraft;
    board: BoardLabel | null;
    devices: BoardLabel[];
    busy: boolean;
    formVersion: number;
    percent?: number;
    feedback: string;
    downloadLink?: DownloadLink;
    updateDraft(change: Partial<TransferDraft>): void;
    beginDrag(event: PointerInput): void;
    moveDrag(event: PointerInput): void;
    endDrag(event: PointerEvent): void;
    openHistory(): void;
    close(): void;
    cancel(): void;
    startTransfer(): void;
  }

  function channelOptions() {
    const {h} = window.preact;
    return [h('option', {value:'serial'}, '串口'), h('option', {value:'adb'}, 'USB ADB'), h('option', {value:'ssh'}, 'SSH')];
  }
  function TransferFields({draft, busy, devices, updateDraft}: Pick<DialogProps, 'draft' | 'busy' | 'devices' | 'updateDraft'>) {
    const {h, Fragment} = window.preact;
    const {mode, channel, destinationKey, destinationChannel, source, target, overwrite} = draft;
    return h(Fragment, null,
      h('label', {class:'ft-field'}, '操作',
        h('select', {id:'ft-mode', value:mode, disabled:busy, onChange:(event: Selection) => {
          const value = event.currentTarget.value;
          if (value === 'upload' || value === 'download' || value === 'copy') updateDraft({mode:value});
        }}, h('option', {value:'upload'}, '本地上传到板子'), h('option', {value:'download'}, '从板子下载到本地'),
        h('option', {value:'copy'}, '复制到另一块板子'))),
      h('label', {class:'ft-field'}, h('span', {id:'ft-channel-label'}, mode === 'copy' ? '源通路' : '传输通路'),
        h('select', {id:'ft-channel', disabled:busy, value:channel,
          onChange:(event: Selection) => updateDraft({channel:event.currentTarget.value})}, channelOptions())),
      h('label', {id:'ft-local-field', class:'ft-field', hidden:mode !== 'upload'}, '本地文件',
        h('input', {id:'ft-file', type:'file', onChange:event => {
          const file = event.currentTarget.files?.[0];
          updateDraft({file, target:!draft.target && file ? '/tmp/' + file.name : draft.target});
        }})),
      h('label', {id:'ft-source-field', class:'ft-field', hidden:mode === 'upload'}, '板端源路径',
        h('input', {id:'ft-source', type:'text', placeholder:'/home/ubuntu/file.bin', spellcheck:false, value:source,
          onInput:event => updateDraft({source:event.currentTarget.value})})),
      h('label', {id:'ft-target-device-field', class:'ft-field', hidden:mode !== 'copy'}, '目标开发板',
        h('select', {id:'ft-target-device', value:destinationKey, disabled:busy || mode !== 'copy',
          onChange:(event: Selection) => updateDraft({destinationKey:event.currentTarget.value})},
        devices.map(item => h('option', {value:item.key, key:item.key}, item.serial ? item.key + ' · SN ' + item.serial : item.key)))),
      h('label', {id:'ft-destination-channel-field', class:'ft-field', hidden:mode !== 'copy'}, '目标通路',
        h('select', {id:'ft-destination-channel', value:destinationChannel, disabled:busy || mode !== 'copy',
          onChange:(event: Selection) => updateDraft({destinationChannel:event.currentTarget.value})}, channelOptions())),
      h('label', {id:'ft-target-field', class:'ft-field', hidden:mode === 'download'}, '板端目标路径',
        h('input', {id:'ft-target', type:'text', placeholder:'/tmp/file.bin', spellcheck:false, value:target,
          onInput:event => updateDraft({target:event.currentTarget.value})})),
      h('label', {id:'ft-overwrite-field', class:'ft-check', hidden:mode === 'download'},
        h('input', {id:'ft-overwrite', type:'checkbox', checked:overwrite,
          onChange:event => updateDraft({overwrite:event.currentTarget.checked})}), '允许覆盖已存在的目标文件'));
  }
  export function TransferDialog({
    draft, busy, devices, updateDraft, formVersion, board, percent, feedback, downloadLink,
    beginDrag, moveDrag, endDrag, openHistory, close, cancel, startTransfer,
  }: DialogProps) {
    const {h, Fragment} = window.preact;
    return h(Fragment, null,
      h('div', {class:'ft-head', title:'拖动标题可移动窗口', onPointerDown:beginDrag, onPointerMove:moveDrag,
        onPointerUp:endDrag, onPointerCancel:endDrag},
        h('div', null, h('strong', {id:'ft-title'}, '文件传输'), h('small', {id:'ft-board'},
          board && (board.serial ? board.key + ' · SN ' + board.serial : board.key))),
        h('div', {class:'ft-head-actions'}, h('button', {id:'ft-history', type:'button', 'aria-haspopup':'dialog',
          onClick:openHistory}, '传输记录'), h('button', {id:'ft-close', type:'button', onClick:close}, '关闭'))),
      h('p', {class:'ft-intro'}, '串口和 USB ADB 无需板卡联网。SSH 使用已配置的连接。任务提交后可在「传输记录」中查看进度和结果。'),
      h(TransferFields, {key:formVersion, draft, busy, devices, updateDraft}),
      h('progress', {id:'ft-progress', max:100, value:percent}),
      h('div', {id:'ft-status', role:'status'}, feedback,
        downloadLink && h('a', {class:'log-download', href:downloadLink.href, download:downloadLink.name}, '保存到本地')),
      h('div', {class:'ft-actions'},
        h('button', {id:'ft-cancel', type:'button', disabled:!busy, onClick:cancel}, '取消传输'),
        h('button', {id:'ft-start', type:'button', class:'pri', disabled:busy || (draft.mode === 'copy' && !draft.destinationKey),
          onClick:startTransfer}, '开始传输')));
  }
}
