import type {createSettingsClient} from './client';
import {SerialEditor} from './serial-editor';
import {addressFields, driverDocument, examples, exportDriver, maxDriverBytes, newBinding, type Binding} from './serial-profile';

const {Component, h, createRef} = window.preact;
type Props = {
  api: ReturnType<typeof createSettingsClient>;
  hardware: string;
  externalConfig: boolean;
  edit(active: boolean): void;
  stage(hardware: string): void;
};
type State = {editing?: {row: Binding; index: number}; checking: boolean; error: string};

function connection(row: Binding) {
  const fields = addressFields(row.profile);
  return h('small', null,
    h('span', {'data-i18n-ignore':''}, [row.profile.version, row.serial, row.port].filter(Boolean).join(' · ')),
    fields.slot && h('span', null, ' · ', h('span', null, '槽位编号'), ' ', row.slot),
    fields.unit && h('span', null, ' · ', h('span', null, '设备地址'), ' ', row.unit));
}

export class SerialDrivers extends Component<Props, State> {
  state: State = {checking:false, error:''};
  private input = createRef<HTMLInputElement>();
  private stopped = false;

  componentWillUnmount() { this.stopped = true; }

  private edit(row: Binding, index = -1) {
    this.setState({editing:{row, index}, error:''});
    this.props.edit(true);
  }

  private async download(row: Binding) {
    if (this.state.checking) return;
    this.setState({checking:true, error:''});
    try {
      // The advanced JSON editor may still hold an unvalidated draft.
      const result = await this.props.api.previewDriver(JSON.stringify(row.profile), row.slot, row.unit);
      if (!this.stopped) exportDriver(result.profile);
    } catch (error) {
      if (!this.stopped) this.setState({error:error instanceof Error ? error.message : '无法读取驱动'});
    } finally {
      if (!this.stopped) this.setState({checking:false});
    }
  }

  private async load(file: File) {
    if (this.state.checking) return;
    this.setState({checking:true, error:''});
    try {
      if (file.size > maxDriverBytes) throw new Error('驱动文件不能超过 64 KiB。');
      const source = new TextDecoder('utf-8', {fatal:true}).decode(await file.arrayBuffer());
      // Send the original JSON before parsing it in the browser. In particular
      // duplicate properties must not silently collapse into the last value.
      const result = await this.props.api.importDriver(source);
      if (!this.stopped) this.edit(newBinding(result.profile));
    } catch (error) {
      if (!this.stopped) this.setState({error:error instanceof Error ? error.message : '无法读取驱动'});
    } finally {
      if (!this.stopped) this.setState({checking:false});
    }
  }

  render({api, hardware, externalConfig, stage, edit}: Props, {editing, error, checking}: State) {
    const heading = h('div', {class:'driver-heading'}, h('h3', null, '自制串口驱动'),
      !editing && h('button', {type:'button', disabled:checking, onClick:() => this.input.current?.click()},
        checking ? '正在校验驱动…' : '导入驱动'));
    let parsed;
    try {
      parsed = driverDocument(hardware);
    } catch {
      return h('div', {role:'alert'}, '硬件动作配置无法读取，请先在高级刷机设置中修正。');
    }
    const {doc, rows} = parsed;
    function save(next: Binding[]) {
      if (next.length) doc.serial_drivers = next;
      else delete doc.serial_drivers;
      stage(JSON.stringify(doc, null, 2));
    }
    const update = (i: number, row: Binding) => {
      const next = rows.slice();
      next[i < 0 ? rows.length : i] = row;
      this.setState({editing:undefined});
      save(next);
    };
    const external = externalConfig && h('p', {class:'driver-origin'},
      '硬件接线来自外部文件。保存修改后，本工位将使用设置中的副本，原文件保持不变。');
    if (editing) return h('div', {class:'serial-drivers'}, heading, external,
      h(SerialEditor, {api, editing:editing.index >= 0, binding:editing.row,
        cancel:() => { this.setState({editing:undefined}); edit(false); },
        stage:row => update(editing.index, row)}));
    return h('div', {class:'serial-drivers'}, heading,
      h('input', {hidden:true, type:'file', id:'driver-file', accept:'.json,application/json', ref:this.input,
        onChange:event => {
          const file = event.currentTarget.files?.[0];
          event.currentTarget.value = '';
          if (file) void this.load(file);
        }}),
      h('p', null, '从示例开始，按设备手册修改指令。导入和导出只包含协议。'),
      h('div', {class:'driver-samples'}, examples.map(({sample, label, detail}) =>
        h('button', {key:sample.id, type:'button', disabled:checking, 'data-driver-sample':sample.id,
          onClick:() => this.edit(newBinding(sample))},
          h('strong', null, label), h('small', null, detail)))),
      error && h('p', {role:'alert'}, error),
      external,
      rows.map((row, i) => h('div', {class:'driver-row', key:i, 'data-driver':row.profile.id},
        h('div', {class:'driver-description'},
          h('strong', {'data-i18n-ignore':''}, row.profile.name),
          connection(row)),
        h('span', {class:'board-plugin-status', 'data-state':row.enabled ? 'installed' : 'disabled'}, row.enabled ? '已启用' : '已停用'),
        h('div', {class:'driver-buttons'},
          h('button', {type:'button', disabled:checking, onClick:() => this.edit(row, i)}, '编辑'),
          h('button', {type:'button', disabled:checking,
            onClick:() => row.enabled ? update(i, {...row, enabled:false}) : this.edit({...row, enabled:true}, i)},
            row.enabled ? '停用' : '配置并启用'),
          h('button', {type:'button', disabled:checking, onClick:() => void this.download(row)}, '导出驱动'),
          h('button', {type:'button', disabled:checking, 'data-add-wiring':'',
            onClick:() => this.edit({...row, serial:'', enabled:false, allow_agent:false})}, '添加接线'),
          h('button', {type:'button', disabled:checking, onClick:() => {
            if (window.confirm(window.DeckLabI18n.translate('从设置中移除此驱动及其接线？'))) save(rows.filter((_, n) => i !== n));
          }}, '移除驱动')))),
      !!rows.length && h('p', null, '保存并应用后，在目标板的「电源与启动」中使用。'));
  }
}
