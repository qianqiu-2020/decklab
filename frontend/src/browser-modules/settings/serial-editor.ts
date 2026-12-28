import type {createSettingsClient, DriverDevice} from './client';
import {addressFields, bytes, convertProfile, exportDriver, replyHex, simulatedReply,
  type Binding, type DriverAction, type Preview, type Profile} from './serial-profile';

const {Component, h} = window.preact;
type Props = {
  api: ReturnType<typeof createSettingsClient>;
  binding: Binding;
  editing: boolean;
  cancel(): void;
  stage(row: Binding): void;
};
type State = {
  draft: Binding; index: number; preview: Preview | null; error: string;
  devices: DriverDevice[]; reply: string; testing: boolean; result: Preview | null;
};

const baudRates = [1200,2400,4800,9600,19200,38400,57600,115200,230400,460800,921600];
const standard = ['power-on', 'power-off', 'reset', 'wake', 'enter-download'];
const asNumber = (value: number) => Number.isFinite(value) ? value : '';
const message = (e: unknown) => e instanceof Error ? e.message : '无法读取驱动';
const userText = {'data-i18n-ignore':''};

function field(title: string, value: string, change: (value: string) => void, attrs: Record<string, unknown> = {}) {
  return h('label', null, title, h('input', {type:'text', value, spellcheck:false, autoComplete:'off',
    onInput:event => change(event.currentTarget.value), ...attrs}));
}
function numeric(title: string, value: number, change: (value: number) => void, min: number, max: number) {
  return h('label', null, title, h('input', {type:'number', min, max, value:asNumber(value),
    onInput:event => change(event.currentTarget.valueAsNumber)}));
}

export class SerialEditor extends Component<Props, State> {
  state: State = {
    draft:{...this.props.binding, profile:convertProfile(this.props.binding.profile, 'display')},
    index:0, preview:null, error:'', devices:[], reply:'', testing:false, result:null,
  };
  private stopped = false;
  private timer?: ReturnType<typeof setTimeout>;
  private generation = 0;

  componentDidMount() {
    if (this.base instanceof Element) this.base.closest('.settings-body')?.scrollTo(0, 0);
    this.preview(0);
    void this.props.api.driverDevices().then(({devices}) => {
      if (!this.stopped && Array.isArray(devices)) this.setState({devices});
    }).catch(() => {}); // Offline bindings can still be entered manually.
  }
  componentWillUnmount() {
    this.stopped = true;
    clearTimeout(this.timer);
  }

  private preview(delay = 220) {
    clearTimeout(this.timer);
    const generation = ++this.generation;
    this.setState({preview:null, error:'', result:null, testing:false});
    this.timer = setTimeout(() => void this.check(generation), delay);
  }

  private async check(generation: number, test = false) {
    const {draft, index, reply} = this.state;
    const {slot, unit, profile} = draft;
    try {
      const step = profile.actions[index];
      const trial = test ? {action_id:step.id, reply_hex:replyHex(reply, step.format)} : undefined;
      const checked = await this.props.api.previewDriver(JSON.stringify(convertProfile(profile, 'wire')), slot, unit, trial);
      if (this.stopped || this.generation !== generation) return;
      const frame = checked.frames?.[index];
      if (!frame || frame.id !== step.id || checked.profile?.id !== profile.id)
        throw new Error('预览结果与当前驱动不一致，请重新校验。');
      if (test) this.setState({result:checked, testing:false, error:''});
      else this.setState({preview:checked, reply:simulatedReply(frame.example_hex, step.format), error:''});
    } catch (error) {
      if (!this.stopped && this.generation === generation) this.setState({error:message(error), testing:false});
    }
  }

  private update(patch: Partial<Binding>, index = this.state.index) {
    this.setState(({draft}) => ({draft:{...draft, ...patch}, index}));
    if (patch.profile || 'unit' in patch || 'slot' in patch) this.preview();
  }

  private profile(patch: Partial<Profile>, index = this.state.index) {
    const {draft} = this.state;
    const profile = {...draft.profile, ...patch};
    const fields = addressFields(profile);
    const valid = (v: number) => Number.isInteger(v) && v >= 0 && v <= 255;
    // An unfinished number must not keep a now-hidden field invalid.
    this.update({profile,
      slot:fields.slot || valid(draft.slot) ? draft.slot : 0,
      unit:fields.unit || valid(draft.unit) ? draft.unit : 1}, index);
  }

  private action(patch: Partial<DriverAction>) {
    const {index, draft:{profile}} = this.state;
    const actions = profile.actions.slice();
    const step = actions[index] = {...actions[index], ...patch};
    if (!step.unit || step.format !== 'text' || !step.expect.includes('{value}')) delete step.unit;
    this.profile({actions});
  }

  private simulation(step: DriverAction) {
    const {index, preview, error, testing, result, reply} = this.state;
    const frame = preview?.frames[index];
    return h('div', {class:'driver-trial'},
      h('div', {class:'driver-heading'}, h('h4', null, '模拟收发'), h('small', null, '不会打开串口')),
      frame && h('div', {class:'driver-bytes'}, h('span', null, '发送 HEX'),
        h('code', userText, bytes(frame.send_hex))),
      frame && h('div', {class:'driver-reply'},
        field(step.format === 'text' ? '模拟应答 · 文本' : '模拟应答 · HEX', reply, value => {
          this.generation++;
          this.setState({reply:value, result:null, testing:false, error:''});
        }, {class:'driver-code', id:'driver-reply', maxLength:1024}),
        h('button', {type:'button', disabled:testing, id:'driver-check',
          onClick:() => {
            this.setState({result:null, testing:true, error:''});
            void this.check(++this.generation, true);
          }}, '检查应答')),
      error && h('div', {role:'alert'}, error, !frame && h('button', {type:'button', onClick:() => this.preview(0)}, '重新校验')),
      !frame && !error && h('span', {role:'status'}, '正在校验驱动…'),
      result && h('div', {role:'status', class:result.matched ? 'driver-match' : 'driver-mismatch'},
        result.matched ? '应答匹配' : '应答不匹配，请核对内容和结束符。',
        result.reading && h('strong', userText, ' · ' + result.reading.value + ' ' + result.reading.unit)));
  }

  private binding() {
    const {draft, devices} = this.state;
    const boards = devices.filter(d => d.serial);
    const ports = devices.filter(d => d.alive && !d.serial && d.dev && !d.controller);
    return h('div', {class:'driver-wiring'},
      h('label', {class:'driver-option'}, h('input', {type:'checkbox', checked:draft.enabled, id:'driver-enable',
        onChange:e => this.update({enabled:e.currentTarget.checked})}), '在本工位启用'),
      h('p', null, draft.enabled ? '请选择专用控制口。应用后该端口将停止采集终端日志。' : '可先保存为停用状态，稍后接线。'),
      h('div', {class:'driver-fields'},
        field('目标板号', draft.serial, serial => this.update({serial}), {list:'driver-boards', id:'driver-serial', placeholder:'选择或填写板号'}),
        field('专用控制口', draft.port, port => this.update({port}), {list:'driver-ports', id:'driver-port', placeholder:'COM5 / /dev/ttyUSB1'}),
        h('datalist', {id:'driver-boards'}, boards.map(d => h('option', {value:d.serial, label:d.label || d.serial}))),
        h('datalist', {id:'driver-ports'}, ports.map(d => h('option', {value:d.dev, label:d.label || d.dev})))),
      h('label', {class:'driver-option'}, h('input', {type:'checkbox', checked:draft.allow_agent,
        onChange:e => this.update({allow_agent:e.currentTarget.checked})}), '允许已获本板控制权的 Agent 调用'));
  }

  render({editing, stage, cancel}: Props, {draft, index, preview}: State) {
    const {profile, slot, unit} = draft;
    const {actions} = profile, step = actions[index];
    const text = step.format === 'text';
    const fields = addressFields(profile);
    const wired = draft.serial.trim() && draft.port.trim();
    return h('div', {class:'driver-editor'},
      h('div', {class:'driver-fields'},
        field('驱动名称', profile.name, name => this.profile({name}), {id:'driver-name', maxLength:64}),
        h('label', null, '波特率 · 8N1', h('select', {value:profile.baud,
          onChange:(e: Event & {currentTarget: HTMLSelectElement}) => this.profile({baud:Number(e.currentTarget.value)})},
          baudRates.map(baud => h('option', {value:baud}, baud))))),
      h('details', {class:'driver-info'}, h('summary', null, '标识、版本与超时'),
        h('div', {class:'driver-fields'},
          field('驱动标识', profile.id, id => this.profile({id}), {maxLength:48}),
          field('版本', profile.version, version => this.profile({version}), {maxLength:32}),
          numeric('超时（毫秒）', profile.timeout_ms, timeout_ms => this.profile({timeout_ms}), 200, 10000))),
      h('div', {class:'driver-heading'}, h('h4', null, '动作'),
        h('select', {'aria-label':'选择动作', id:'driver-actions', value:index, ...userText,
          onChange:(e: Event & {currentTarget: HTMLSelectElement}) => {
            this.setState({index:Number(e.currentTarget.value)});
            this.preview(0);
          }}, actions.map((action, i) => h('option', {value:i}, action.label || action.id || '—'))),
        h('button', {type:'button', disabled:actions.length >= 32, onClick:() => this.profile({actions:[...actions,
          {id:'', label:'', format:'text', send:'', expect:''}]}, actions.length)}, '添加动作'),
        h('button', {type:'button', disabled:actions.length < 2, onClick:() =>
          this.profile({actions:actions.filter((_, i) => i !== index)}, Math.max(0,index - 1))}, '移除动作')),
      h('div', {class:'driver-fields'},
        field('按钮名称', step.label, label => this.action({label}), {maxLength:64}),
        field('动作标识', step.id, id => this.action({id}), {list:'driver-standard', maxLength:48, placeholder:'read-voltage'}),
        h('datalist', {id:'driver-standard'}, standard.map(id => h('option', {value:id}))),
        h('label', null, '指令格式', h('select', {value:step.format, id:'driver-format',
          onChange:(e: Event & {currentTarget: HTMLSelectElement}) => this.action({format:e.currentTarget.value === 'text' ? 'text' : 'hex'})},
          h('option', {value:'text'}, '文本 · ASCII'), h('option', {value:'hex'}, '十六进制 · HEX'))),
        text && step.expect.includes('{value}') &&
          field('读数单位', step.unit || '', unit => this.action({unit}), {maxLength:16, placeholder:'V'}),
        field('发送指令', step.send, send => this.action({send}), {class:'driver-code', id:'driver-send'}),
        field('预期应答', step.expect, expect => this.action({expect}), {class:'driver-code', id:'driver-expect'})),
      h('p', null, text ? '用 \\r 和 \\n 表示回车和换行。{value} 可读取带结束符的数值。' :
        '每字节写两位十六进制数，末尾可加 {crc16} 自动计算 Modbus 校验。'),
      h('details', {class:'driver-info'},
        h('summary', null, '动作标识如何对应操作按钮？'),
        h('p', null, '标准动作沿用工位的按钮名称。其他标识会在「电源与启动」中添加自定义按钮。'),
        h('p', null, 'power-on 上电 · power-off 断电 · reset 复位 · wake 唤醒 · enter-download 进入下载模式')),
      (fields.slot || fields.unit) && h('div', {class:'driver-fields'},
        fields.slot && numeric('槽位 {slot}', slot, slot => this.update({slot}), 0, 255),
        fields.unit && numeric('设备地址 {unit}', unit, unit => this.update({unit}),
          fields.modbus ? 1 : 0, fields.modbus ? 247 : 255)),
      fields.modbus && h('p', null, '设备地址填 1–247，不能填广播地址 0。继电器示例的第一路填槽位 0。'),
      fields.slot && !fields.modbus && h('p', null, '按设备手册填写槽位，数值按原样发送。'),
      this.simulation(step),
      this.binding(),
      h('div', {class:'driver-buttons'},
        h('button', {type:'button', onClick:cancel}, '取消'),
        h('button', {type:'button', disabled:!preview, onClick:() => preview && exportDriver(preview.profile)}, '导出驱动'),
        h('button', {type:'button', class:'pri', id:'driver-stage', disabled:!preview || draft.enabled && !wired,
          onClick:() => preview && stage({...draft, serial:draft.serial.trim(), port:draft.port.trim(), profile:preview.profile})},
          editing ? '更新草稿' : '加入设置草稿')));
  }
}
