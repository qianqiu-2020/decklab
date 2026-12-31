import {defaults, musePiPro, usbLengths, lineColor, stationPlan, cableList, type Layout, type RackLayout, type Route} from './station-plan';
import {bayPorts, baySupply, firstDiagramBay, initialRackPlan, layerNames, mixedBays, museModel, port as label, RackDiagram, RackSetup,
  trayDownload, trayNote, trayPlacement} from './station-layout';

import {StationMonitor, type Example} from './station-monitor';
import {StationMarkers, placeMarkers} from './station-markers';
import {SlotGuide} from './wiring-diagram';
import type {Inspection, Target} from './station-status';

const {h, Component, Fragment} = window.preact;

export type Plan = ReturnType<typeof stationPlan>;
export interface StationView {
  plan: Plan;
  focus: number;
}
type SceneProps = StationView & {selectLayer: (focus: number) => void; inspect?:Inspection};
export type PlanSettings = Layout & {focus: number; detail: boolean; chosen: number};
type Props = {guide: import('./model').WiringGuide; example?:Example; locate?: (target:Target,peer:boolean) => void};
type State = PlanSettings & {estimating: boolean; monitor:boolean};

const museSupply = 'K1 共用左侧 USB-C 口供电和刷机。使用可传数据且供电足够的接口和线缆，先核对坞口供电能力。';
const controllerUsb = 'PCB1 背面的 USB-C 用数据线接拓展坞 09，给 ESP32 供电并收发串口指令。';

function lengthCell(r: Route, detail: boolean) {
  return h('td', {'data-port':r.port || undefined},
    h('strong', null, String(r.kind === 'usb' ? r.stock : r.needed)), detail && h('small', null, r.path+' + '+(r.needed - r.path)+' = '+r.needed));
}

export class StationPlanner extends Component<Props, State> {
  state = {...(this.props.guide.plan ?? initialRackPlan().plan), estimating:false, monitor:!!this.props.guide.showRackStatus};

  componentDidUpdate() {
    const {estimating, monitor, ...settings} = this.state;
    const {guide} = this.props;
    guide.plan = settings;
    guide.showRackStatus = monitor;
  }

  private change(layout: RackLayout, focus: number) {
    // The last board edited or inspected in 3D need not be the first one to fit.
    const {guide} = this.props;
    guide.diagramBay = firstDiagramBay(layout);
    guide.diagramChanges = undefined;
    guide.wiringMode = undefined;
    guide.photo = undefined;
    guide.rackPort = undefined;
    this.setState({...layout, focus});
    guide.rackStorage?.save(layout);
  }

  render({guide, example, locate}: Props, state: State) {
    const plan = stationPlan(state);
    const {focus, detail} = state;
    const lan = plan.routes.filter(r => r.kind === 'lan');
    const slider = (field: 'gap' | 'switchGap' | 'computer' | 'reserve', name: string, min: number, max: number) =>
      h('label', null, h('span', null, name, h('strong', null, state[field]+' cm')),
        h('input', {type:'range', min, max, step:5, value:state[field], 'aria-label':name,
          'data-spacing':field, onInput:(event: Event) => {
            const value = Number((event.currentTarget as HTMLInputElement).value);
            this.setState({...state, [field]:value});
          }}));
    const line = (kind: Route['kind'], layer = 0) =>
      plan.routes.find(route => route.kind === kind && route.layer === layer)!;
    const layer = plan.boards[focus-1];
    const occupied = plan.boards.filter(b => b.board !== 'empty');
    const switched = occupied.find(b => b.switched);
    const hasMuse = occupied.some(b => b.board === musePiPro);
    const selectLayer = (focus: number) => this.setState({focus});
    const count = occupied.length;
    return h('section', {className:'wiring-guide station-planner'},
      h('div', {className:'wiring-stage-head'},
        h('h2', {id:'wiring-guide-step-title', tabIndex:-1}, state.estimating ? '按桌面间距估算线长' : 'U4-F 四层工位'),
        h('div', {className:'station-tabs'},
          h('button',{type:'button',id:'station-design','aria-pressed':!state.monitor && !state.estimating,
            onClick:() => this.setState({monitor:false,estimating:false})},'布线'),
          (guide.watchRack || example) && h('button',{type:'button',id:'station-monitor','aria-pressed':state.monitor,
            onClick:() => this.setState({monitor:true,estimating:false})},example ? '异常演示' : '现场状态'),
          h('button', {type:'button', id:'wiring-station-toggle', 'aria-pressed':state.estimating,
            onClick:() => this.setState({monitor:false,estimating:!state.estimating})}, state.estimating ? '返回工位全景' : '估算线长'))),
      state.monitor ? h(StationMonitor,{plan,focus,selection:guide,watch:guide.watchRack,example,locate:locate || (() => {}),
        preview:inspect => h(StationDisplay,{plan,focus:inspect.selected.layer,selectLayer,inspect})}) :
      h('div', {className:'station-overview', hidden:state.estimating},
        h(SlotGuide, {advice:'只看日志无需板控。按层选板型或「空层」。从下往上接 Board0–3 时，Board0 选「第 1 层」。「自动」优先选 CoM260。Pico-ITX 和 MUSE Pi Pro 接板控前，请硬件同事引出 4 根公头线。'}),
        h('div', {className:'station-workbench'},
          h(StationDisplay, {plan, focus, selectLayer}),
          h(RackSetup, {boards:plan.boards, focus, layout:state, selectLayer,
            change:(layout, next) => this.change(layout, next)})),
        (!count || !!layer) && h('div', {className:'station-layer-strip'},
          h('p', {'aria-live':'polite'}, layer ? [
            h('strong', null, layerNames[focus]+' · '+layer.board+' · Board'+layer.slot),
            ' · '+bayPorts(focus)+' · ',
            baySupply(layer),
          ] : '机架为空，请先选择板型。')),
        h('div', {className:'station-endpoints'},
          layer?.board === 'Pico' && h('label', {className:'station-mount'}, '本层 Pico',
            h('select', {value:state.acrylic[focus-1] ? 'acrylic' : 'posts', 'aria-label':'本层 Pico 底部安装方式',
              onChange:(event: Event) => {
                const acrylic = [...state.acrylic];
                acrylic[focus-1] = (event.currentTarget as HTMLSelectElement).value === 'acrylic';
                this.setState({acrylic});
                guide.rackStorage?.save({...state, acrylic});
              }}, h('option', {value:'acrylic'}, '保留亚克力底板'), h('option', {value:'posts'}, '仅铜柱'))),
          h('div',{className:'station-hub-strip','aria-label':'拓展坞端口'},
            plan.boards.map(b => h('button',{type:'button',key:b.layer,'data-pair':b.layer,
              disabled:b.board === 'empty', 'aria-pressed':focus === b.layer, onClick:() => selectLayer(b.layer)},
              h('small',null,b.layer+'F'),h('b',null,label(2*b.layer-1)),h('b',null,label(2*b.layer)))),
            h('span',null,h('small',null,'PCB1'),'09'), h('span',null,h('small',null,'备用'),'10')),
          h('details',{className:'station-help'},h('summary',null,'接口对照'),
            h('p',null,'01–08 按层配对，奇数接刷机 OTG，偶数接 USB 转串口。09 接 PCB1，10 备用。电脑接坞的独立上行口。'),
            hasMuse && h('p',null,museSupply),
            h('p',null,controllerUsb),
            h('p',null,switched
              ? '适配器接四个 USB 口对面的 DC IN，侧边 DC OUT 接'+layerNames[switched.layer]+' CoM260。'
              : 'PCB1 的 DC IN 和 DC OUT 留空。'),
            h('a', {href:'/static/wiring/u4f-ports.jpg', target:'_blank', rel:'noopener noreferrer'}, '电源与板控接线图（默认示例）'))),
        trayNote()),
      state.estimating && h('div', {className:'station-estimate'},
        h('div', {className:'station-measures'},
          h('div', {className:'station-sliders'},
            slider('switchGap', '交换机到机架', 5, 40), slider('gap', '机架到坞', 10, 60),
            slider('computer', '坞到电脑', 10, 120), slider('reserve', '每线余量', 5, 35)),
          h('div', {className:'station-network'},
            h('strong', null, '左侧 8 口交换机 · 网线含余量'),
            h('div', null, lan.map(r => h('span', {key:r.port, 'data-lan':r.port, 'data-active':focus > 0 && focus === r.layer},
              'LAN '+r.port, h('strong', null, r.needed+' cm')))),
            h('small', null, '1–4 口按层号接开发板，5 口接电脑，6–8 口备用。')),
          h('div', {className:'station-extra'}, ([
            ['controller','PCB1 到坞'], ['host','坞到电脑'], ['hubPower','坞电源'],
          ] as const).map(([kind, name]) => {
            const r = line(kind);
            return h('span', {key:kind}, name, h('strong', null, ' '+(kind === 'hubPower' ? r.needed : r.stock)+' cm'),
              detail && h('small', null, r.path+' + '+state.reserve+' = '+r.needed));
          })),
          h('div', {className:'station-dc'},
            switched ? h(Fragment, null,
              h('strong', null, layerNames[switched.layer], ' · slot0（Board0）可切断供电'),
              h('p', null, 'PCB1 四个 USB 口对面是 DC IN，侧边是 DC OUT。'),
              h('p', null, '12 V / 6 A → PCB1 DC IN ', line('dcIn', switched.layer).needed+' cm',
                ' → DC OUT → CoM260 DC IN ', line('power', switched.layer).needed+' cm'),
              h('small', null, '供电列只计该层的 DC 转 DC 输出线。开关供电与按电源键是两个动作。'))
              : h('strong', null, count ? 'PCB1 的 DC IN 和 DC OUT 留空。' : '机架为空，请先选择板型。'),
            hasMuse && h('p',null,museSupply)),
          h('details', {className:'station-help'},
            h('summary', null, '供电与换板说明'),
            h('p', null, 'Pico 和 CoM260 各用一只 12 V / 6 A 适配器。Pico 使用 DC 转 ATX 线。核对圆头尺寸、极性及板控通路额定值。交换机和拓展坞另用配套电源。'),
            h('p', null, 'PCB1 的 Board0–3 接板上按键，和串口分开。换板前断开目标层供电、网线、OTG、串口和板控接头，长线留在机架两侧。'),
            h('p', null, '试抽假设按键焊线带可拔接头。若实物是一整根线，请先从 PCB1 端拔下并理出整根线。'))),
        h('div', {className:'station-results'},
          h('div', {className:'station-choice'},
            !!count && h('label', null, '试选刷机线', h('select', {value:state.chosen, id:'station-usb-length',
              onChange:(event: Event) => this.setState({chosen:Number((event.currentTarget as HTMLSelectElement).value)})},
            usbLengths.map(n => h('option', {key:n, value:n}, n/100+' m')))),
            count ? h('span', null, '统一选购', h('strong', null, ' '+Math.max(...plan.routes.filter(r => r.kind === 'usb').map(r => r.stock))/100+' m × '+count))
              : h('span', null, '无需板端线材')),
          h('a', {id:'station-csv', download:'DeckLab-U4F-接线清单.csv',
            href:'data:text/csv;charset=utf-8,'+encodeURIComponent(cableList(plan))}, '下载当前接线清单（CSV）'),
          h('div', {className:'station-key'},
            h('strong', null, '刷机选购 / 其余需长（cm）'),
            h('label', null, h('input', {type:'checkbox', checked:detail,
              onChange:() => this.setState({detail:!detail})}), '显示路径 + 余量')),
          !!count && h('table', {className:'station-lengths'},
            h('thead', null, h('tr', null, ['层 / 板型', '坞口', 'OTG', '串口', '板控', '供电', '所选线余量'].map(name => h('th', {key:name, scope:'col'}, name)))),
            h('tbody', null, occupied.map(({board, slot, layer:n}) => h('tr', {key:n, 'data-active':focus === n},
              h('th', {scope:'row'}, n+' · '+board, h('small', null, 'Board'+slot)),
              h('td', null, label(n*2-1)+' / '+label(n*2)),
              ...(['usb','uart','control'] as const).map(kind => lengthCell(line(kind, n), detail)),
              board === musePiPro ? h('td', null, '同 OTG') : lengthCell(line('power', n), detail),
              h('td', {'data-margin':state.chosen-line('usb', n).needed},
                state.chosen >= line('usb', n).needed ? '+'+(state.chosen-line('usb', n).needed)
                  : '−'+(line('usb', n).needed-state.chosen)))))),
          h('p', {className:'log-note'}, '间距按外壳边缘量。按 60 × 220 mm 顶插坞估算，刷机线按所售规格向上取整。负数表示计入余量后还差的长度。串口含转接器尾线，供电只算低压侧。'))));
  }
}

type Renderer = typeof import('./station-3d');
type Display = import('./station-3d').ViewOptions;
let moduleRetries = 0;

const cables = [
  ['all', '全部线束'], ['lan', '网线'], ['usb', '刷机 USB'], ['uart', '日志串口'],
  ['power', '供电'], ['control', '板控'], ['controller', 'PCB1 USB'], ['host', '电脑上行'],
] as const;

function portNote(angle: number, kind: Display['kind'], {focus, plan}: StationView) {
  const layer = plan.boards[focus-1];
  const switched = plan.boards.find(b => b.switched);
  const source = switched ? layerNames[switched.layer]+' CoM260' : '';
  if (angle === 6 && layer) return layer.board === musePiPro
    ? '先停任务、关机，拔下 USB-C、网线、串口和板控接头。理开长线后按住左前弹扣，托底水平抽出。'
    : layer.board === 'CoM260'
    ? '先停任务、断电，拔下本层五组线并拨到两侧。按住左前弹扣，托底水平抽出。图中隐藏已拔长线。'
    : '先停任务、断电，拔下本层五组线并拨到两侧。仅保留 ATX 短线和带接头的按键尾线。按住左前弹扣，托底水平抽出。';
  if (angle === 5) {
    if (kind === 'power') return switched ? '适配器接四个 USB 口对面的 DC IN，侧边 DC OUT 接'+source+'。'
      : 'PCB1 的 DC IN 和 DC OUT 留空。';
    if (kind === 'controller') return controllerUsb;
    return '正对四个口，左上 Board2、左下 Board3、右上 Board0、右下 Board1。';
  }
  if (layer?.board === musePiPro) {
    if (kind === 'power' || kind === 'usb') return museSupply;
    if (kind === 'control') return layer.slot === 0
      ? '公头按焊点核对，飞线颜色不限。ESP32 红白母头接 FDL 隔离常开触点，白线母头不能接地。绿黑母头接 PWR 电源键。'
      : '公头按焊点核对，飞线颜色不限。ESP32 红白母头接 FDL 隔离常开触点，白线母头不能接地。绿黑母头接 RST 复位键。';
    if (kind === 'uart') return 'J24 只看靠板边的外排。从 USB-C 端跳过两根，第 3、4、5 根依次接转接器 GND、RX、TX。转接器的电源线不接。';
    if (kind === 'all') return ['网口与 USB-A 朝前，左侧 USB-C 供电及刷机，右侧 J24 接串口。', museModel];
  }
  if (angle === 4 && focus) {
    if (kind === 'lan') return '正对接口，把网线插入 RJ45 口。交换机端口号与层号一致。';
    if (layer.board === 'CoM260') {
      if (kind === 'usb') return 'CoM260 刷机线接网口右侧的 USB-C。';
      if (kind === 'power') return layer.switched ? 'CoM260 前面板左边的圆口接 PCB1 DC OUT。' : 'CoM260 前面板左边的圆口接独立适配器。';
      if (kind === 'control') return layer.slot === 0 ? 'J14 从 PWR_BTN 起数，第 1、2 根接电源键，第 3、4 根接下载键。' : 'J14 从 PWR_BTN 起数，第 5、6 根接复位键，第 3、4 根接下载键。';
      if (kind === 'uart') return layer.slot === 0 ? 'J14 从 PWR_BTN 起数，第 6 根接地，第 9、10 根依次接转接器 RX、TX。' : 'J14 从 PWR_BTN 起数，第 2 根接地，第 9、10 根依次接转接器 RX、TX。';
      return 'CoM260 前面接圆口电源、网线和 OTG，后面 J14 接板控和串口。';
    }
    if (kind === 'control') return layer.slot === 0
      ? '从散热器侧看，FDL 在左、PWR 在右。实装时保留散热器。公头按焊点核对，飞线颜色不限。'
      : '从散热器侧看，RST 在左、FDL 在右。实装时保留散热器。公头按焊点核对，飞线颜色不限。';
    if (kind === 'uart') return '串口接白色电源座旁的三根排针。';
    if (kind === 'usb') return '面向机架，Pico 的两个 USB-C 中靠内侧的是 OTG。';
    return 'Pico 板底白色两针座接 DC 转 ATX。圆头靠近本层前沿，别垂进下层抽屉的路径。';
  }
  if (kind === 'control') return '橙色路径是 ESP32 专用 USB 控制线。母头看线色，公头看焊点。点「板端特写」核对。';
  if (kind === 'power') {
    if (layer && !layer.switched) return layer.board === 'Pico' ? '本层由独立适配器经 DC 转 ATX 供电。' : 'CoM260 前面板左边的圆口接独立适配器。';
    return switched ? 'PCB1 DC OUT → '+source+' DC IN' : 'PCB1 的 DC IN 和 DC OUT 留空。';
  }
  return '';
}

function centerIcon() {
  return h('svg', {width:16,height:16,viewBox:'0 0 24 24',fill:'none',stroke:'currentColor',
    'stroke-width':'1.8','stroke-linecap':'round','aria-hidden':'true'},
    h('path',{d:'M8 4H4v4m12-4h4v4M4 16v4h4m8 0h4v-4'}),h('circle',{cx:12,cy:12,r:3}));
}

class RackPreview extends Component<SceneProps & {failed: () => void}, Pick<Display, 'angle' | 'kind' | 'travel'> & {ready:boolean}> {
  state = {angle:0, kind:'all' as Display['kind'], travel:72, ready:false};
  private readonly request = new AbortController();
  private readonly canvas = window.preact.createRef<HTMLCanvasElement>();
  private view?: ReturnType<Renderer['mount']>;

  private options(): Display {
    const {plan,focus,inspect} = this.props;
    if (!inspect) return {plan,focus,...this.state};
    const {selected:{kind},angle} = inspect;
    return {plan, focus, kind, travel:0, inspect:true,
      angle:angle === 'rack' ? 7 : angle === 'peer' ? kind === 'control' ? 5 : kind === 'lan' ? 9 : 8 : kind === 'controller' ? 5 : 4,
      project:project => {
        const root = this.canvas.current?.parentElement?.querySelector<HTMLElement>('.station-markers');
        if (root) placeMarkers(root,inspect.markers,project);
      }};
  }

  componentDidMount() {
    const {signal} = this.request;
    const url = '/static/station-3d.js' + (moduleRetries ? '?retry=' + moduleRetries : '');
    const failed = () => {
      if (!signal.aborted) this.props.failed();
    };
    if (typeof window.WebGL2RenderingContext === 'undefined') return failed();
    // Avoid a stale renderer if the guide closes while the browser imports the module or decodes the GLB.
    const module: Promise<Renderer> = import(url);
    module.catch(() => { moduleRetries++; });
    void module.then(async viewer => {
      if (signal.aborted) return;
      const rack = await viewer.loadRack(signal);
      if (signal.aborted) return;
      this.view = viewer.mount(this.canvas.current!, rack, failed);
      this.view.update(this.options());
      this.setState({ready:true});
    }).catch(failed);
  }

  componentDidUpdate() {
    if ((this.state.angle === 4 || this.state.angle === 6) && !this.props.focus) {
      this.setState({angle:2});
      return;
    }
    this.view?.update(this.options());
  }

  componentWillUnmount() {
    this.request.abort();
    this.view?.dispose();
  }

  private select(angle: number, kind: Display['kind']) {
    if ((angle === 4 || angle === 6) && !this.props.focus) {
      const first = this.props.plan.boards.find(b => b.board !== 'empty');
      if (!first) return;
      this.props.selectLayer(first.layer);
    }
    if (angle === 6) kind = 'all';
    if (angle === 4 && (kind === 'host' || kind === 'controller')) kind = 'all';
    if (angle === 5 && !['all','control','controller','power'].includes(kind)) kind = 'all';
    if (angle === this.state.angle && kind === this.state.kind) this.view?.reset();
    else this.setState({angle, kind});
  }

  render() {
    const {angle, kind, ready} = this.state;
    const inspect = this.props.inspect;
    if (inspect) return h('section',{className:'station-scene', 'aria-busy':!ready},
      h('div',{className:'station-viewport station-live-stage',
        style:{minHeight:44+Math.max(0,inspect.markers.filter(m => m.side === 'right').length-1)*35+'px'}},
        h('canvas',{ref:this.canvas,'aria-label':'三维端口定位'}),
        ready ? h(StationMarkers,{inspect}) : h('span',{role:'status'},'正在加载 3D 工位…'),
        h('button',{type:'button',className:'station-recenter',title:'复位视角','aria-label':'复位视角',
          onClick:() => this.view?.reset()},centerIcon())));
    const note = portNote(angle,kind,this.props);
    const empty = this.props.plan.boards.every(b => b.board === 'empty');
    return h('section', {className:'station-scene', 'aria-busy':!ready},
      h('div', {className:'station-viewport'},
        h('canvas', {ref:this.canvas, 'aria-label':'四层工位三维接线模型'}),
        !ready && h(Fragment, null, h(StationPoster, this.props), h('span', {role:'status'}, '正在加载 3D 工位…')),
        h('div', {className:'station-tools station-angles'}, ['整机', '俯视', '机架特写', '背面', '板端特写', 'PCB1', '试抽'].map((name, i) =>
          h('button', {key:i, type:'button', 'data-angle':i, 'aria-pressed':angle === i, disabled:empty && (i === 4 || i === 6),
            onClick:() => this.select(i, kind)}, name))),
        h('button',{type:'button',className:'station-recenter', title:'拖动旋转，滚轮或双指缩放。再次点当前视角复位。',
          'aria-label':'复位视角',onClick:() => this.view?.reset()},centerIcon())),
      angle === 6 ? h('label', {className:'station-travel'}, '托盘拉出距离',
        h('input', {type:'range', min:0, max:116, step:1, value:this.state.travel,
          onInput:(event: Event) => this.setState({travel:Number((event.currentTarget as HTMLInputElement).value)})}),
        h('output', null, this.state.travel+' mm'))
      : h('div', {className:'station-tools station-cables'}, cables.map(([key, name]) =>
        h('button', {type:'button', key, 'data-kind':key, 'aria-pressed':kind === key,
          onClick:() => {
            const next = angle < 4 ? angle : key === 'host' ? 0 : key === 'controller' ? 5
              : angle === 5 && ['uart','usb','lan'].includes(key) ? 4 : angle;
            this.select(next, key);
          }},
        h('i', {style:{background:key === 'all' ? '#798899' : lineColor[key]}}), name))),
      note && h('p', {className:'station-port-note', 'aria-live':'polite'},note));
  }
}

function StationPoster({plan, focus}: StationView) {
  const matches = (bays: RackLayout['bays']) => !plan.slot0 && plan.bays.every((board, i) =>
    board === bays[i] && (board !== 'Pico' || plan.acrylic[i] === defaults.acrylic[i]));
  if (matches(mixedBays)) return h('img', {className:'station-poster', src:'/static/wiring/u4f-lite-k1.jpg', alt:'第 4 层放置 K1 MUSE Pi Pro 的 U4-F 机架'});
  if (matches(defaults.bays)) return h('img', {className:'station-poster', src:'/static/wiring/u4f-rack.jpg', alt:'装好四块开发板与底部控制板的 U4-F 机架'});
  return h(RackDiagram, {boards:plan.boards, focus});
}

class StationDisplay extends Component<SceneProps, {failed:boolean}> {
  state = {failed:typeof window.WebGL2RenderingContext === 'undefined'};

  render(props: SceneProps) {
    return this.state.failed ? h('div', {className:'station-fallback'},
      props.inspect ? h('div',{className:'station-flat'},props.inspect.markers.map(m =>
        h('button',{key:m.id,type:'button','data-flat':m.id,'data-tone':m.tone,'aria-pressed':m.active,
          onClick:() => props.inspect!.pick(m.target,m.side === 'right')},
        m.target.layer ? layerNames[m.target.layer] : 'PCB1', ' · ', m.caption, m.activity && [' · ', m.activity.label],
        m.tone === 'warn' || m.tone === 'bad' ? ' !' : ''))) :
      h('div', {className:'station-viewport'}, h(StationPoster, props)),
      h('p', {role:'status'}, '3D 预览不可用。仍可调整板型、查看接线并估算线长。',
        h('button', {type:'button', id:'station-3d', onClick:() => this.setState({failed:false})}, '重试 3D')))
      : h(RackPreview, {...props, failed:() => this.setState({failed:true})});
  }
}

function ModelHelp() {
  return h('details', {className:'station-help'},
    h('summary', null, '第一次打印，选哪个文件？'),
    h('p', null, '用 Bambu Studio 打开整套 3MF。项目按 X2D、0.4 mm 喷嘴和 PLA Basic 排盘，打印前请按实际设备和耗材重新切片并检查预览。'),
    h('dl', null, [
      ['3MF', '打印用。这套机架已排好零件，需另选打印机、喷嘴和耗材。'],
      ['STL', '用三角形描述外形，适合单件补打，导入后核对尺寸和摆放方向。'],
      ['STEP / STP', '同一种工程模型，供建模软件量尺寸、改托盘和检查装配。'],
      ['GLB', '用于三维预览。本页用它展示机架和板卡，线束随间距调整。'],
      ['OBJ / MTL', 'OBJ 存外形，MTL 存材质。将两个文件放在一起，打开 OBJ。'],
    ].map(([name, explanation]) => h('div', {key:name}, h('dt', null, name), h('dd', null, explanation)))));
}

// The ten images use the same cells as the printable 2220 × 3140 sheet.
// Render one photo at a time and let the user open the whole sheet at full size.
const assemblySheet = '/static/wiring/u4f-lite-assembly.jpg';
const assembly = [
  ['清点零件','侧板 × 2 · 底架 × 1 · 横梁 × 2 · 滑片 × 2 · 楔销 × 10 · 通用托盘 × 4'],
  ['辨认左侧板','开口朝前，锁槽在左。导轨向上，垫高侧板，留出四个榫孔。'],
  ['对齐底架与横梁','梁拱朝上。装上底架和两根横梁，合上右板，夹稳后立正。'],
  ['插入八枚楔销','小头朝下，平面贴板。对角轻按，确认空架不晃。'],
  ['固定控制板 PCB1','PCB1 四口朝前。滑片短指朝左后、右前，各插一枚销，检查滑片能否退出。'],
  ['放入 K1 MUSE Pi Pro',trayPlacement['muse-pi-pro'],museModel],
  ['放入 Pico 高版或低版',trayPlacement.pico],
  ['放入 CoM260',trayPlacement.com260],
  ['推入抽屉并检查回弹','从下往上，对准同层导轨。托底保持水平，按住左前弹扣推到底。松手后轻拉抽屉，只检查弹扣是否回位。'],
  ['单独取出一层','停任务、断电拔线，理开线束。按住左前弹扣，托底水平抽出，平放后向上取板。前端无防坠挡块。'],
];

function SpareParts() {
  return h('details', {className:'station-help'},
    h('summary', null, '补打通用托盘或加强左板'),
    h('p', null, trayDownload(), ' · ', '单件试切约 34 g，预计打印 1 小时 12 分钟。'),
    h('p', null, '托盘左前侧下沉时，只需按机架版本补打加强左板。量前缘到前上榫孔中心的距离，左右板须同版。'),
    h('a', {href:'/static/wiring/u4f-lite-left.3mf',download:'DeckLab-U4F-Lite-Left.3mf'},'轻量版左板 · 54.5 mm'),
    ' · ',h('a', {href:'/static/wiring/u4f-left.3mf',download:'DeckLab-U4F-Left.3mf'},'原版左板 · 28.5 mm'));
}

export class RackAssembly extends Component<Props, {step:number}> {
  state = {step:0};

  render(_:Props, {step}: {step:number}) {
    const [title,note,detail] = assembly[step];
    const left = 88 + (step%2)*1048, top = 421 + Math.floor(step/2)*518;
    const go = (step:number) => this.setState({step});
    return h('section', {className:'wiring-guide wiring-assembly'},
      h('a', {className:'wiring-step-graphic', href:assemblySheet, target:'_blank', rel:'noopener noreferrer',
        title:'轻量版十步装配图'}, h('img', {src:assemblySheet, alt:title,
        style:{left:-100*left/518+'%',top:-100*top/379+'%',width:100*2220/518+'%'}})),
      h('div', null,
        h('h2', {id:'wiring-guide-step-title', tabIndex:-1}, '打印并组装 U4-F 免螺丝机架'),
        h('div',{className:'wiring-steps',role:'group','aria-label':'装配步骤'},
          assembly.map(([name],i) => h('button',{key:i,type:'button','data-assembly':i+1,title:name,
            'aria-pressed':i === step,onClick:() => go(i)},i+1))),
        h('div',{'aria-live':'polite'},h('h3',null,title),h('p',null,note),
          detail && h('p', {className:'log-note'}, detail)),
        h('div', {className:'wiring-step-nav'},
          h('button',{type:'button',disabled:step === 0,onClick:() => go(step-1)},'上一步'),
          h('button',{type:'button',disabled:step === assembly.length-1,onClick:() => go(step+1)},'下一步'),
          h('a', {href:assemblySheet,target:'_blank',rel:'noopener noreferrer'},'轻量版十步装配图')),
        trayNote(),
        h('a', {className:'wiring-download', href:'/static/wiring/u4f-lite.3mf', download:'DeckLab-U4F-Lite.3mf'}, '下载轻量版 3MF · 4 盘 21 件'),
        h('p', {className:'log-note'}, '轻量版试切约 331 g，尚待实物试装。换板前断电拔线，托盘平放，检查板底和线束有无干涉。'),
        h(SpareParts, {}),
        h('details', {className:'station-help'},
          h('summary', null, '分盘与原版对照'),
          h('p', null, '前两盘各有 2 只通用托盘。第三盘是底架、横梁、滑片和 10 枚楔销。第四盘是两块侧板。'),
          h('p', null, '原版试切约 456 g。轻量版前横梁后移 26 mm，两块侧板要用同一版本。'),
          h('a', {href:'/static/wiring/u4f-kit.3mf', download:'DeckLab-U4F.3mf'}, '下载原版 3MF'),
          ' · ', h('a', {href:'/static/wiring/u4f-assembly.jpg', target:'_blank', rel:'noopener noreferrer'}, '查看原版十步装配图')),
        h(ModelHelp, {})));
  }
}
