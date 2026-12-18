import {defaults, usbLengths, layers, lineColor, stationPlan, type Layout, type Route} from './station-plan';

const {h, Component, Fragment} = window.preact;

export type Plan = ReturnType<typeof stationPlan>;
export interface StationView {
  plan: Plan;
  focus: number;
}
export type PlanSettings = Layout & {focus: number; detail: boolean; chosen: number};
type Props = {guide: import('./model').WiringGuide};
type State = PlanSettings & {estimating: boolean};

function label(port: number) {
  return String(port).padStart(2, '0');
}

function lengthCell(r: Route, detail: boolean) {
  return h('td', {'data-port':r.port || undefined},
    h('strong', null, String(r.kind === 'usb' ? r.stock : r.needed)), detail && h('small', null, r.path+' + '+(r.needed - r.path)+' = '+r.needed));
}

export class StationPlanner extends Component<Props, State> {
  state = {...defaults, focus:0, detail:false, chosen:50, ...this.props.guide.plan, estimating:false};

  componentWillUnmount() {
    const {estimating, ...settings} = this.state;
    this.props.guide.plan = settings;
  }

  render(_: Props, state: State) {
    const plan = stationPlan(state);
    const {focus, detail} = state;
    const lan = plan.routes.filter(r => r.kind === 'lan');
    const slider = (field: keyof Layout, name: string, min: number, max: number) =>
      h('label', null, h('span', null, name, h('strong', null, state[field]+' cm')),
        h('input', {type:'range', min, max, step:5, value:state[field], 'aria-label':name,
          'data-spacing':field, onInput:(event: Event) => {
            const value = Number((event.currentTarget as HTMLInputElement).value);
            this.setState({...state, [field]:value});
          }}));
    const line = (kind: Route['kind'], layer = 0) =>
      plan.routes.find(route => route.kind === kind && route.layer === layer)!;
    const layer = layers[focus-1];
    return h('section', {className:'wiring-guide station-planner'},
      h('div', {className:'wiring-stage-head'},
        h('h2', {id:'wiring-guide-step-title', tabIndex:-1}, state.estimating ? '按桌面间距估算线长' : 'U4-F 四层工位'),
        h('button', {type:'button', id:'wiring-station-toggle', 'aria-pressed':state.estimating,
          onClick:() => this.setState({estimating:!state.estimating})}, state.estimating ? '返回工位全景' : '估算线长')),
      h('div', {className:'station-overview', hidden:state.estimating},
        h(StationDisplay, {plan, focus}),
        h('div', {className:'station-layer-strip'},
          h('div', {className:'station-layers', role:'group', 'aria-label':'从下往上选层'}, [0,1,2,3,4].map(i =>
            h('button', {key:i, type:'button', 'aria-pressed':focus === i, 'data-layer':i,
              onClick:() => this.setState({focus:i})}, ['全部', '第 1 层', '第 2 层', '第 3 层', '第 4 层'][i]))),
          h('p', {'aria-live':'polite'}, layer ? [
            h('strong', null, layer.board + ' · Board' + layer.slot), ' · OTG ' + label(focus*2-1) + ' · UART ' + label(focus*2) + ' · LAN ' + focus,
          ] : '从下往上数。每层接一条刷机 USB、一条串口线。')),
        h('p', {className:'log-note'}, '01–08 按层配对，奇数接刷机 OTG，偶数接 USB 转串口。09 接 PCB1，10 备用。电脑接坞的独立上行口。')),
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
            h('strong', null, '第 2 层 · slot0（Board0）可切断供电'),
            h('p', null, '12 V / 6 A → PCB1 DC IN ', line('dcIn', 2).needed+' cm',
              ' → DC OUT → CoM260 DC IN ', line('power', 2).needed+' cm'),
            h('small', null, '供电列第 2 层只算 DC 转 DC 输出线。开关供电与按电源键是两个动作。')),
          h('details', {className:'station-help'},
            h('summary', null, '供电与换板说明'),
            h('p', null, '每板各用一只 12 V / 6 A 适配器。三块 Pico 分别使用 DC 转 ATX 线。核对圆头尺寸、极性及板控通路额定值。交换机和拓展坞另用配套电源。'),
            h('p', null, 'PCB1 的 Board0–3 接板上按键，和串口分开。换板前断开目标层供电、网线、OTG、串口和板控接头，长线留在机架两侧。'))),
        h('div', {className:'station-results'},
          h('div', {className:'station-choice'},
            h('label', null, '试选刷机线', h('select', {value:state.chosen, id:'station-usb-length',
              onChange:(event: Event) => this.setState({chosen:Number((event.currentTarget as HTMLSelectElement).value)})},
            usbLengths.map(n => h('option', {key:n, value:n}, n/100+' m')))),
            h('span', null, '四层统一选', h('strong', null, ' '+Math.max(...plan.routes.filter(r => r.kind === 'usb').map(r => r.stock))/100+' m'))),
          h('div', {className:'station-key'},
            h('strong', null, '刷机选购 / 其余需长（cm）'),
            h('label', null, h('input', {type:'checkbox', checked:detail,
              onChange:() => this.setState({detail:!detail})}), '显示路径 + 余量')),
          h('table', {className:'station-lengths'},
            h('thead', null, h('tr', null, ['层 / 板型', '坞口', 'OTG', '串口', '供电', '所选线余量'].map(name => h('th', {key:name, scope:'col'}, name)))),
            h('tbody', null, layers.map(({board, slot}, i) => h('tr', {key:i, 'data-active':focus === i+1},
              h('th', {scope:'row'}, (i+1)+' · '+board, h('small', null, 'Board'+slot)),
              h('td', null, label(i*2+1)+' / '+label(i*2+2)),
              ...(['usb','uart','power'] as const).map(kind => lengthCell(line(kind, i+1), detail)),
              h('td', {'data-margin':state.chosen-line('usb', i+1).needed},
                state.chosen >= line('usb', i+1).needed ? '+'+(state.chosen-line('usb', i+1).needed)
                  : '−'+(line('usb', i+1).needed-state.chosen)))))),
          h('p', {className:'log-note'}, '间距按外壳边缘量。按 60 × 220 mm 顶插坞估算，刷机线按所售规格向上取整。负数表示计入余量后还差的长度。串口含转接器尾线，供电只算低压侧。'))));
  }
}

type Renderer = typeof import('./station-3d');
type Display = import('./station-3d').ViewOptions;
let moduleRetries = 0;

const cables = [
  ['all', '全部线束'], ['lan', '网线'], ['usb', '刷机 USB'], ['uart', '日志串口'],
  ['power', '供电'], ['controller', '板控'], ['host', '电脑上行'],
] as const;

class RackPreview extends Component<StationView & {failed: () => void}, Pick<Display, 'angle' | 'kind'> & {ready:boolean}> {
  state = {angle:0, kind:'all' as Display['kind'], ready:false};
  private readonly request = new AbortController();
  private readonly canvas = window.preact.createRef<HTMLCanvasElement>();
  private view?: ReturnType<Renderer['mount']>;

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
      this.view.update({...this.props, ...this.state});
      this.setState({ready:true});
    }).catch(failed);
  }

  componentDidUpdate() {
    this.view?.update({...this.props, ...this.state});
  }

  componentWillUnmount() {
    this.request.abort();
    this.view?.dispose();
  }

  render() {
    const {angle, kind, ready} = this.state;
    return h('section', {className:'station-scene', 'aria-busy':!ready},
      h('div', {className:'station-viewport'},
        h('canvas', {ref:this.canvas, 'aria-label':'四层工位三维接线模型'}),
        !ready && h(Fragment, null, h(StationPoster, {}), h('span', {role:'status'}, '正在加载 3D 工位…')),
        h('div', {className:'station-tools station-angles'}, ['整机', '俯视', '机架特写', '背面'].map((name, i) =>
          h('button', {key:i, type:'button', 'data-angle':i, 'aria-pressed':angle === i,
            onClick:() => angle === i ? this.view?.reset() : this.setState({angle:i})}, name))),
        h('small', null, '拖动旋转，滚轮或双指缩放。再次点当前视角复位。')),
      h('div', {className:'station-tools station-cables'}, cables.map(([key, name]) =>
        h('button', {type:'button', key, 'data-kind':key, 'aria-pressed':kind === key,
          onClick:() => this.setState({kind:key})},
        h('i', {style:{background:key === 'all' ? '#798899' : lineColor[key]}}), name))));
  }
}

function StationPoster() {
  return h('img', {className:'station-poster', src:'/static/wiring/u4f-rack.jpg', alt:'装好四块开发板与底部控制板的 U4-F 机架'});
}

class StationDisplay extends Component<StationView, {failed:boolean}> {
  state = {failed:typeof window.WebGL2RenderingContext === 'undefined'};

  render(props: StationView) {
    return this.state.failed ? h('div', {className:'station-fallback'},
      h('div', {className:'station-viewport'}, h(StationPoster, {})),
      h('p', {role:'status'}, '3D 预览不可用，已显示装配效果图。可以继续接线。',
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

export function RackAssembly() {
  return h('section', {className:'wiring-guide wiring-assembly'},
    h('img', {src:'/static/wiring/u4f-rack.jpg', alt:'U4-F 机架的抽屉开口朝前，控制板在底部'}),
    h('div', null,
      h('h2', {id:'wiring-guide-step-title', tabIndex:-1}, '打印并组装 U4-F 免螺丝机架'),
      h('p', null, '已有机架或直接在桌面接线，可以跳过这一步。'),
      h('a', {className:'wiring-download', href:'/static/wiring/u4f-kit.3mf', download:'DeckLab-U4F.3mf'}, '下载整架 3MF · 4 盘 21 件'),
      h('ol', null,
        h('li', null, '前两盘是 3 只 Pico 托盘和 1 只 CoM260 托盘。第三盘是底架、横梁、滑片和 10 枚楔销。第四盘是两块侧板。'),
        h('li', null, '导轨开口朝前，有凹槽的侧板在左。合好底架与两根横梁，对角交替插入 8 枚楔销。'),
        h('li', null, '确认架体平稳。把 PCB1 放到底架上，四个接口朝前。推入两侧滑片，用余下两枚楔销锁紧。')),
      h('a', {href:'/static/wiring/u4f-assembly.jpg', target:'_blank', rel:'noopener noreferrer'}, '查看十步装配图'),
      h(ModelHelp, {})));
}
