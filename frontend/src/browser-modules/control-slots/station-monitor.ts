import {defined, type DeviceUsage} from '../device-directory/usage-model';
import {ethernetSpeed, type NicChoices} from './station-runtime';
import {markers} from './station-markers';
import {layerNames, port} from './station-layout';
import {musePiPro} from './station-plan';
import {portTitle, problem, followController, rackStatus, samePort, type Inspection, type RackSnapshot, type BayStatus,
  type RackChoice, type WatchRack, type Signal, type Target, type Reading} from './station-status';
import type {Plan} from './station-planner';
import type {ComponentChildren} from 'preact';
const {h, Component} = window.preact;

export type Example = (plan:Plan, scenario:string, reconnected:boolean) => RackSnapshot;
interface Props {
  plan: Plan;
  focus: number;
  watch?: WatchRack;
  selection: {rackController?:RackChoice; rackPort?:Target};
  example?: Example;
  preview: (inspect:Inspection) => ComponentChildren;
  locate: (target:Target, peer:boolean) => void;
}
interface State {
  snapshot: RackSnapshot;
  controller: RackChoice;
  chosen?: Target;
  angle: Inspection['angle'];
  scenario: string;
  reconnected: boolean;
  nics: NicChoices;
}

function StatusIcon({reading}: {reading:Reading}) {
  return h('span',{className:'station-dot', 'aria-hidden':'true'},
    problem(reading) ? '!' : reading.tone === 'good' ? '✓' : reading.tone === 'bound' ? '↔' : '·');
}

function Usage({data,now,started}: {data:DeviceUsage; now:number; started?:number}) {
  // A historical sample can survive a reconnect. Only show recent values,
  // alongside their sample time, and never use them to judge a jack.
  const age = now - (data.sampled_at || 0);
  if (!data.sampled_at || data.sampled_at < (started || 0) || !(age >= 0 && age <= 300)) return null;
  const values = [
    ['CPU',data.cpu], ['内存',data.memory?.percent], ['磁盘',data.disk?.percent],
  ] as const;
  const meters = values.flatMap(([label,value]) => !defined(value) || value < 0 || value > 100 ? [] : [
    h('div', {key:label},h('span',null,label),h('b',null,Math.round(value)+'%'),
      h('progress',{max:100,value,'aria-label':label})),
  ]);
  if (!meters.length) return null;
  return h('div',{className:'station-usage'},meters,
    h('time', {title:'采样时间'}, new Date(data.sampled_at*1000).toTimeString().slice(0,8)));
}

function Facts({row}: {row:BayStatus}) {
  const d = row.device;
  if (!d) return null;
  const flash = d.usb_wiring?.flash, adb = d.usb_wiring?.adb;
  const items = [
    ['SN',row.serial], ['主机名',d.alive && (d.hostname || d.info?.hostname)],
    ['串口',d.alive && d.dev], ['USB',d.management_mode !== 'port' && flash?.current && flash.state === 'verified' && flash.path],
    ['ADB',d.management_mode !== 'port' && adb?.current && adb.state === 'verified' && adb.path],
    ['SSH', d.links?.ssh?.state === 'connected' && '已连接'],
    ['IP',d.alive && d.info?.ips?.join(' · ')],
  ].filter(pair => !!pair[1]);
  if (!items.length) return null;
  return h('details', {className:'station-facts'}, h('summary', null, '设备详情'),
    h('dl', null, items.map(([name,value]) => h('div', {key:String(name)},
      h('dt',null,name),h('dd',{'data-i18n-ignore':name !== 'SSH' ? '' : undefined},value)))));
}

const shared:Target = {layer:0,kind:'controller'};
const kinds = ['uart','usb','lan','control'] as const;
const names:Record<Signal,string> = {uart:'日志串口',usb:'刷机 USB',lan:'有线网口',control:'板控',controller:'控制器'};
function portHint(target:Target, reading:Reading, row?:BayStatus) {
  if (target.kind === 'controller') return 'PCB1 后侧 USB-C';
  if (target.kind === 'control') {
    if (!row || row.bay.board === 'empty') return '';
    if (row.bay.board === musePiPro) return row.bay.slot === 0 ? 'FDL 隔离触点 + PWR' : 'FDL 隔离触点 + RST';
    return row.bay.board === 'CoM260' ? row.bay.slot === 0 ? 'J14 从 PWR_BTN 起 · 1–4' : 'J14 从 PWR_BTN 起 · 3–6'
      : row.bay.slot === 0 ? 'FDL + PWR' : 'FDL + RST';
  }
  if (target.kind === 'lan') {
    if (row?.download) return '下载模式下暂无网口读数';
    if (reading.tone === 'bad') return '检查网线两端和交换机';
    if (reading.tone === 'warn') return '先在板上启用网口';
    if (reading.tone === 'good') return row?.lan.ports?.length === 1 ? 'RJ45 · 链路接通' : '链路接通';
    return row?.lan.ports && !row.lan.picked ? '选择实际接线的网口' : '需 ADB、SSH 或空闲串口采样';
  }
  if (target.kind === 'usb') return reading.tone === 'warn' ? '先核对板号和 USB 路径' :
    row?.bay.board === musePiPro ? '左侧 USB-C · 供电与刷机共用' :
    row?.bay.board === 'CoM260' ? '网口右侧 USB-C' : '内侧 USB-C';
  if (row?.bay.board === musePiPro) return 'J24 外排从 USB-C 端起 · 3–5';
  return row?.bay.board === 'CoM260' ? (row.bay.slot === 0 ? 'J14 从 PWR_BTN 起 · 6 / 9 / 10' : 'J14 从 PWR_BTN 起 · 2 / 9 / 10') :
    'TX ↔ RX · GND';
}

export class StationMonitor extends Component<Props,State> {
  state:State = {snapshot:{state:'loading'}, controller:this.props.selection.rackController || {key:''},
    chosen:this.props.selection.rackPort, angle:'rack', scenario:'both', reconnected:false, nics:new Map()};
  private unwatch?: () => void;

  componentDidMount() {
    this.unwatch = this.props.watch?.(snapshot => {
      this.setState(before => {
        const nics = new Map(before.nics);
        for (const id of nics.keys()) {
          const previous = before.snapshot.state === 'ready' && before.snapshot.devices.find(d => d.connection_id === id);
          if (!previous || snapshot.state !== 'ready' || !snapshot.devices.some(d => d.alive && d.connection_id === id &&
              d.key === previous.key && d.serial === previous.serial && d.capture_started === previous.capture_started))
            nics.delete(id);
        }
        return {snapshot,nics,controller:followController(snapshot,before.controller)};
      });
    });
  }
  componentWillUnmount() {
    this.unwatch?.();
    if (!this.props.example) {
      this.props.selection.rackController = this.state.controller;
      this.props.selection.rackPort = this.state.chosen;
    }
  }

  render({plan, focus, preview, example, locate}:Props, state:State) {
    const snapshot = example ? example(plan,state.scenario,state.reconnected) : state.snapshot;
    const rack = rackStatus(plan,snapshot,state.controller.key,state.controller.identity,state.nics);
    const {rows,issues,options,key,message} = rack;
    const first = rows.find(r => r.bay.layer === focus && r.bay.board !== 'empty') ||
      rows.find(r => r.device) || rows.find(r => r.bay.board !== 'empty');
    const previous = state.chosen;
    const chosen = previous && rows[previous.layer-1]?.bay.board === 'empty' &&
      !issues.some(p => samePort(p,previous)) ? undefined : previous;
    const selected:Target = chosen || issues[0] || (first ? {layer:first.bay.layer,kind:first.lan.ports ? 'lan' : 'uart'} : shared);
    const row = rows[selected.layer-1];
    const empty = row?.bay.board === 'empty';
    const {kind,layer} = selected;
    const reading = rack.reading(selected);
    const lan = row?.lan;
    const manual = lan?.connection && state.nics.get(lan.connection);
    const portIndex = issues.findIndex(p => samePort(p,selected));
    const choose = (target:Target,angle:Inspection['angle'] = 'rack') =>
      this.setState({chosen:target,angle});
    const pick = (target:Target, zoom:boolean) => choose(target, zoom && state.angle === 'rack'
      ? target.kind === 'control' && problem(rack.reading(target)) ? 'peer' : 'device' : 'rack');
    const view:Inspection = {angle:state.angle,selected,markers:markers(plan,rack,selected,state.angle),pick};
    const caption = portTitle(selected,plan);
    const statusButton = (target:Target) => {
      const info = rack.reading(target), active = samePort(target,selected);
      return h('button',{type:'button', key:target.kind, 'data-signal':target.kind,
        'data-tone':info.tone, 'aria-pressed':active, onClick:() => choose(target)},
      h(StatusIcon,{reading:info}), h('span',null,names[target.kind]),
      h('b', null,info.label));
    };
    return h('section',{className:'station-monitor', 'data-source':example ? 'example' : snapshot.state},
      h('div',{className:'station-reader'},
        example ? h('label',null,h('strong',null,'模拟数据'),
          h('select',{id:'station-scenario',value:state.scenario,
            onChange:(e:Event) => {
              const scenario = (e.currentTarget as HTMLSelectElement).value;
              this.setState({scenario, reconnected:false, chosen:scenario === 'normal' ? selected : undefined,angle:'rack',nics:new Map()});
            }},
            h('option',{value:'both'},'串口 + 刷机口'), h('option',{value:'lan'},'网线与板卡状态'),
            h('option',{value:'nics'},'多个网口'), h('option',{value:'serial'},'串口无响应'),h('option',{value:'usb'},'刷机口冲突'),
            h('option',{value:'controller'},'控制器离线'),h('option',{value:'normal'},'恢复连接')))
          : h('label',null,'PCB1', h('select',{id:'station-controller',value:key, disabled:!options.length,
            'aria-label':'现场控制器',onChange:(e:Event) =>
              this.setState({controller:followController(snapshot,{key:(e.currentTarget as HTMLSelectElement).value}),
                chosen:undefined,angle:'rack',nics:new Map()})},
            !key && h('option',{value:'', disabled:true},'选择控制器'),
            key && !options.some(o => o.key === key) && h('option',{value:key},'原控制器'),
            options.map(o => h('option',{key:o.key,value:o.key,'data-i18n-ignore':''},o.name)))),
        example && state.scenario === 'lan' && rows.some(r => r.device) &&
          h('button',{type:'button',id:'station-demo-cable','aria-pressed':state.reconnected,
            onClick:() => this.setState({chosen:issues.find(p => p.kind === 'lan') || selected,
              angle:'rack',reconnected:!state.reconnected})},state.reconnected ? '模拟断开' : '接回网线'),
        !example && snapshot.state === 'ready' && h('time',{title:'设备列表更新时间'},
          new Date(snapshot.serverTime ? snapshot.serverTime*1000 : snapshot.checked).toTimeString().slice(0,8)),
        h('div', {className:'station-alerts',role:'status'},message && h('span',null,message),
          !!issues.length && h('button',{type:'button',id:'station-next-issue', 'data-tone':rack.reading(issues[0]).tone,
            onClick:() => choose(issues[(portIndex+1)%issues.length])},'待核对', ' '+issues.length+' ›'))),
      h('div',{className:'station-workbench'},
        h('div',{className:'station-inspector'}, preview(view),
          h('div',{className:'station-end-switch','data-tone':reading.tone},
            h('button',{type:'button','data-view':'rack','aria-pressed':state.angle === 'rack',
              onClick:() => choose(selected)},'机架'),
            h('button',{type:'button','data-view':'device','aria-pressed':state.angle === 'device',
              disabled:empty, onClick:() => choose(selected,'device')},layer ? layerNames[layer] : 'PCB1', ' · ',
              kind === 'uart' ? 'UART' : kind === 'usb' ? 'OTG' : kind === 'lan' ? 'RJ45' : kind === 'control' ? 'KEY' : 'USB-C'),
            h('i',{'aria-hidden':'true'}),
            h('button',{type:'button','data-view':'peer','aria-pressed':state.angle === 'peer',
              onClick:() => choose(selected,'peer')},kind === 'control' ? 'PCB1 · '+caption : kind === 'lan' ? ['交换机',' · '+caption] : ['坞口',' '+port(kind === 'controller' ? 9 : 2*layer-(kind === 'usb'?1:0))]))),
        h('div',{className:'station-insights'},
          h('div',{className:'station-floor-choices'},
            rows.map(({bay,lan}) => {
              const issue = issues.find(p => p.layer === bay.layer);
              return h('button',{key:bay.layer,type:'button','data-floor':bay.layer, 'aria-pressed':bay.layer === layer,
                disabled:bay.board === 'empty' && !issue, 'data-tone':issue && rack.reading(issue).tone,
                onClick:() => choose(issue || {layer:bay.layer,kind:lan.ports ? 'lan' : 'uart'})},bay.layer+'F',
              issue && h('b',null,'!'));
            }),
            h('button',{type:'button','data-floor':0,'aria-pressed':!layer,'data-tone':rack.link.tone,
              onClick:() => choose(shared)},'PCB1',problem(rack.link) && h('b',null,'!'))),
          h('div',{className:'station-identity'},h('strong',{'data-i18n-ignore':''},row?.name || row?.serial || (row ? 'Board'+row.bay.slot : 'PCB1')),
            h('small', null,row ? [layerNames[layer],' · ', empty ? '空层' : row.bay.board,' · Board'+row.bay.slot] : 'USB 09')),
          row?.device && h('div',{className:'station-activity','data-tone':row.activity.tone},
            h('b',null,row.activity.label),
            row.activity.detail && h('span',{'data-i18n-ignore':''},row.activity.detail)),
          h('div',{className:'station-readings'},row ? empty ? statusButton({layer,kind:'control'}) : kinds.map(signal => statusButton({layer,kind:signal})) : statusButton(shared)),
          h('div',{className:'station-reading','data-tone':reading.tone},
            h('strong',null,caption),
            h('span',null,portHint(selected,reading,row)),
            kind === 'lan' && lan?.ports && lan.connection && (lan.ports.length > 1 || manual) &&
              h('select',{key:lan.connection,id:'station-nic','aria-label':'选择网口',value:manual || '',
                onChange:(e:Event) => {
                  const name = (e.currentTarget as HTMLSelectElement).value;
                  this.setState(before => {
                    const nics = new Map(before.nics);
                    if (name) nics.set(lan.connection!,name);
                    else nics.delete(lan.connection!);
                    return {nics};
                  });
                }},
              h('option',{value:''},manual || lan.picked ? '自动' : '选择网口',
                !manual && lan.picked ? ' · '+lan.picked : ''),
              manual && !lan.picked && h('option',{value:manual,disabled:true,'data-i18n-ignore':''},manual+' · —'),
              lan.ports.map(p => h('option',{key:p.name,value:p.name,'data-i18n-ignore':''},
                p.name+' · '+(p.state === 'up' ? ethernetSpeed(p) || 'UP' :
                  p.state === 'down' ? 'DOWN' : p.state === 'disabled' ? 'OFF' : '—')))),
            reading.detail && h('small',{'data-i18n-ignore':''},reading.detail)),
          snapshot.state === 'ready' && row?.device?.alive && !row.download && row.device.system_usage &&
            h(Usage,{data:row.device.system_usage, now:snapshot.serverTime ?? snapshot.checked/1000,
              started:Math.max(row.device.capture_started || 0,row.device.flash_last_seen || 0)}),
          row && h(Facts,{key:row.bay.layer,row}),
          !!layer && !empty && !example && kind !== 'lan' && h('button',{type:'button',id:'station-photo',onClick:() => locate(selected,state.angle === 'peer')},'查看接口照片',' ↗'),
          h('small',{className:'station-assumption'},'层位、坞口和交换机端口按布线图定位'))));
  }
}
