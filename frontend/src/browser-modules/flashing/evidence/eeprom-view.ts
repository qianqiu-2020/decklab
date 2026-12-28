const {h, Fragment} = window.preact;
const tr = (label: string) => window.DeckLabI18n?.translate(label) ?? label;
type Input<T extends HTMLElement> = import('preact').TargetedEvent<T>;

export type IdentityField = 'mac' | 'serial';
export type IdentityAction = 'eeprom-read' | 'eeprom-save';

interface IdentityProps {
  location: string; required: boolean; disabled: boolean; writeSupported: boolean; pending?: IdentityAction;
  reading: boolean; cancelRead?: () => void; stopping?: boolean;
  current?: {serial: string; mac: string};
  field: IdentityField; value: string; hint: string; note: string;
  input(value: string): void; change(field: IdentityField): void; read(): void; save(): void;
  copyTarget?: () => void;
}
export function IdentityEditor(p: IdentityProps) {
  return h(Fragment,null,
    h('summary',null,p.required ? '核对板载身份' : p.writeSupported ? '修改板载序列号或 MAC' : '板载序列号与 MAC'),
    h('p',{id:'fl-identity-location',class:'fl-hint'},p.location),
    h('button',{type:'button',id:'fl-identity-read',class:p.required ? 'pri' : undefined,disabled:p.disabled,onClick:p.read},p.reading ? '读取中…' : p.pending === 'eeprom-save' ? '查询原修改任务'
      : p.pending === 'eeprom-read' ? '查询原读取任务' : '读取板载身份'),
    p.cancelRead && h('button',{type:'button',id:'fl-identity-cancel',disabled:p.stopping,onClick:p.cancelRead},'取消读取'),
    h('div',{id:'fl-identity-editor',hidden:!p.current},
      h('p',{id:'fl-identity-current',class:'log-note','data-i18n-ignore':''},p.current ? 'SN '+(p.current.serial||'—')+' · MAC '+(p.current.mac||'—') : ''),
      p.copyTarget && h('button',{type:'button',id:'fl-identity-copy-target',onClick:p.copyTarget},'复制 USB 目标信息'),
      h('div',{class:'fl-discovery',hidden:!p.writeSupported},
        h('label',{class:'ft-field'},'修改字段',h('select',{id:'fl-identity-field',value:p.field,
          onChange:(event: Input<HTMLSelectElement>) => p.change(event.currentTarget.value === 'mac' ? 'mac' : 'serial')},
          h('option',{value:'serial'},'板卡序列号'), h('option',{value:'mac'},'以太网基础 MAC'))),
        h('label',{class:'ft-field'},'新值',h('input',{id:'fl-identity-value',type:'text',autoComplete:'off',spellcheck:false,maxLength:32,
          'aria-describedby':'fl-identity-current fl-identity-hint',value:p.value,onInput:(event: Input<HTMLInputElement>) => p.input(event.currentTarget.value)}))),
      h('button',{type:'button',id:'fl-identity-save',class:'pri',hidden:!p.writeSupported,
        disabled:!p.writeSupported || !p.current || p.disabled || !!p.hint,onClick:p.save},'确认修改'),
      h('span',{id:'fl-identity-hint',class:'log-note',role:'status',hidden:!p.hint},tr(p.hint))),
    h('p',{id:'fl-identity-status',class:'log-note',role:'status'},p.note));
}
interface BootProps {disabled: boolean; value: string; saved: string; note: string; lookup: boolean;
  change(value: string): void; save(): void}
export function BootEditor(p: BootProps) {
  return h(Fragment,null,h('summary',null,'修改板上启动介质'),
    h('label',{class:'ft-field'},'EEPROM 优先启动介质',h('select',{id:'fl-boot-priority',value:p.value,disabled:p.disabled || p.lookup,
      onChange:(event: Input<HTMLSelectElement>) => p.change(event.currentTarget.value)},
      h('option',{value:''},'请选择'),h('option',{value:'UFS'},'UFS'),h('option',{value:'SSD'},'SSD / NVMe'),
      h('option',{value:'MMC'},'eMMC / SD'),h('option',{value:'USB'},'USB'))),
    h('button',{type:'button',id:'fl-boot-save',disabled:p.disabled || !p.lookup && (!p.value || p.saved===p.value),onClick:p.save},
      p.lookup ? '查询原修改任务' : '保存到 EEPROM'),
    h('span',{id:'fl-boot-status',class:'log-note',role:'status'},tr(p.note)));
}
