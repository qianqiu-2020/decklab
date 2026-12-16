import {defaults, usbLengths, layers, lineColor, stationPlan, type Layout, type Route} from './station-plan';

const {h, Component} = window.preact;

export type Plan = ReturnType<typeof stationPlan>;
export interface StationView {
  plan: Plan;
  focus: number;
}
type Props = {viewer?: import('preact').ComponentType<StationView>};
type State = Layout & {focus: number; detail: boolean; chosen: number};

function label(port: number) {
  return String(port).padStart(2, '0');
}

// The miniature diagram keeps port labels readable even for very large desk gaps.
function MapView({focus}: StationView) {
  const text = (x: number, y: number, value: string, color = '#183649') =>
    h('text', {x, y, fill:color, 'text-anchor':'middle', 'dominant-baseline':'central'}, value);
  const box = (x: number, y: number, width: number, height: number, fill: string) =>
    h('rect', {x, y, width, height, rx:4, fill});
  const cable = (d: string, stroke: string) =>
    h('path', {d, stroke, 'stroke-width':3, fill:'none', 'stroke-linejoin':'round'});
  return h('svg', {className:'station-map', viewBox:'-105 0 789 300', role:'img',
    'aria-label':'四层机架、交换机、独立电源、十口拓展坞与电脑的接线示意'},
    box(117, 12, 147, 235, '#244359'), box(395, 12, 113, 235, '#244359'),
    box(557, 72, 112, 82, '#314f66'), box(563, 78, 100, 70, '#e7f0f8'),
    box(548, 157, 130, 8, '#688096'), text(613, 110, 'DeckLab'),
    cable('M508 122H557', lineColor.host), text(532, 107, 'USB'),
    text(451, 25, '10 × USB', 'white'), text(60, 20, '12 V / 6 A'),
    box(-98, 12, 81, 235, '#41273d'), text(-58, 29, '8 × LAN', '#fff'),
    cable('M-58 246V277H654V165', lineColor.lan), text(304, 264, 'LAN 5 → PC'),
    text(-58, 222, '5  PC', '#fff'),
    layers.map(({board, slot}, i) => {
      const y = 182 - i * 43;
      const portY = 182 - i * 37;
      return h('g', {key:i, opacity:focus && focus !== i+1 ? .24 : 1},
        box(15, y-13, 81, 26, '#fce4df'), text(55, y, 'DC '+(i+1), '#a03226'),
        cable('M151 223H121V'+y+'H133', '#efaa32'),
        box(-92, y-13, 68, 23, lineColor.lan), text(-58, y-2, 'LAN '+(i+1), '#fff'),
        cable('M-24 '+(y-2)+'H-10V'+(y-17)+'H129', lineColor.lan),
        slot === 0 ? h('g', null,
          cable('M15 '+y+'H0V234H127', lineColor.dcIn), text(54, 224, 'DC IN', '#8e430c'),
          cable('M127 215H107V'+y+'H127', lineColor.power), text(65, 206, 'DC OUT', lineColor.power))
          : cable('M96 '+y+'H127', lineColor.power),
        box(127, y-17, 129, 34, '#fff'), text(191, y, (i+1)+'   '+board+'   B'+slot),
        [lineColor.usb, lineColor.uart].map((color, offset) => {
          const x = 2 * offset - 1;
          const py = portY + x*8;
          return h('g', {key:offset},
            cable('M256 '+(y+x*6)+' C315 '+(y+x*6)+' 332 '+py+' 405 '+py, color),
            box(405, py-7, 93, 14, color),
            text(451, py, label(i*2+1+offset)+'  '+(offset ? 'UART' : 'OTG'), '#fff'));
        }));
    }),
    box(127, 210, 129, 27, '#f4ecff'), text(191, 223, 'PCB1'),
    cable('M256 223H405', lineColor.controller), box(405, 209, 93, 27, lineColor.controller),
    text(451, 222, '09   PCB1', 'white'), text(451, 42, '10   FREE', '#c2dbeb'),
    text(610, 210, 'HUB DC', lineColor.hubPower), cable('M508 210H567', lineColor.hubPower));
}

function lengthCell(r: Route, detail: boolean) {
  return h('td', {'data-port':r.port || undefined},
    h('strong', null, String(r.kind === 'usb' ? r.stock : r.needed)), detail && h('small', null, r.path+' + '+(r.needed - r.path)+' = '+r.needed));
}

export class StationPlanner extends Component<Props, State> {
  state = {...defaults, focus:0, detail:true, chosen:50};

  render({viewer: Viewer = MapView}: Props, state: State) {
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
    return h('section', {className:'station-planner'},
      h('p', null, 'U4 混装示例，层号从下往上数。拓展坞平放在机架右侧，电脑在坞右侧。只模拟布线，不改当前接线。'),
      h('div', {className:'station-sliders'},
        slider('switchGap', '交换机到机架', 5, 40), slider('gap', '机架到坞', 10, 60), slider('computer', '坞到电脑', 10, 120), slider('reserve', '每线余量', 5, 35)),
      h('div', {className:'station-layers'}, [0,1,2,3,4].map(i =>
        h('button', {key:i, type:'button', 'aria-pressed':focus === i, 'data-layer':i,
          onClick:() => this.setState({focus:i})}, ['全部', '第 1 层', '第 2 层', '第 3 层', '第 4 层'][i]))),
      h(Viewer, {plan, focus}),
      h('p', {className:'log-note'}, '01–08 按层配对，奇数接刷机 OTG，偶数接 USB 转串口。09 接 PCB1，10 备用。电脑接坞的独立上行口。'),
      h('div', {className:'station-network'},
        h('strong', null, '左侧 8 口交换机 · 网线含余量'),
        h('div', null, lan.map(r => h('span', {key:r.port, 'data-lan':r.port, 'data-active':focus > 0 && focus === r.layer},
          'LAN '+r.port, h('strong', null, r.needed+' cm')))),
        h('small', null, '1–4 口按层号接开发板，5 口接电脑，6–8 口备用。')),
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
      h('div', {className:'station-extra'}, ([
        ['controller','PCB1 到坞'], ['host','坞到电脑'], ['hubPower','坞电源'],
      ] as const).map(([kind, name]) => {
        const r = line(kind);
        return h('span', {key:kind}, name, h('strong', null, ' '+(kind === 'hubPower' ? r.needed : r.stock)+' cm'),
          detail && h('small', null, r.path+' + '+state.reserve+' = '+r.needed));
      })),
      h('p', {className:'log-note'}, '间距按外壳边缘量。按 60 × 220 mm 顶插坞估算，刷机线按所售规格向上取整。负数表示计入余量后还差的长度。串口含转接器尾线，供电只算低压侧。'),
      h('div', {className:'station-dc'},
        h('strong', null, '第 2 层 · slot0（Board0）可切断供电'),
        h('p', null, '12 V / 6 A → PCB1 DC IN ', line('dcIn', 2).needed+' cm',
          ' → DC OUT → CoM260 DC IN ', line('power', 2).needed+' cm'),
        h('small', null, '供电列第 2 层只算 DC 转 DC 输出线。开关供电与按电源键是两个动作。')),
      h('p', null, '每板各用一只 12 V / 6 A 适配器。三块 Pico 分别使用 DC 转 ATX 线。核对圆头尺寸、极性及板控通路额定值。交换机和拓展坞另用配套电源。'),
      h('p', null, 'PCB1 的 Board0–3 接板上按键，和串口分开。换板前断开目标层供电、网线、OTG、串口和板控接头，长线留在机架两侧。'));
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
      h('div', {className:'station-tools'}, cables.map(([key, name]) =>
        h('button', {type:'button', key, 'data-kind':key, 'aria-pressed':kind === key,
          onClick:() => this.setState({kind:key})},
        h('i', {style:{background:key === 'all' ? '#798899' : lineColor[key]}}), name))),
      h('div', {className:'station-viewport'},
        h('canvas', {ref:this.canvas, 'aria-label':'四层工位三维接线模型'}),
        !ready && h('span', {role:'status'}, '正在加载 3D 工位…')),
      h('div', {className:'station-tools'}, ['整机', '俯视', '机架特写', '背面'].map((name, i) =>
        h('button', {key:i, type:'button', 'data-angle':i, 'aria-pressed':angle === i,
          onClick:() => angle === i ? this.view?.reset() : this.setState({angle:i})}, name))),
      h('small', null, '拖动旋转，滚轮或双指缩放。再次点当前视角复位。黄色为按键线，橙色接 DC IN，红色为板卡供电。插座位置请核对实物。'));
  }
}

class StationDisplay extends Component<StationView, {mode:'map' | '3d' | 'failed'}> {
  state: {mode:'map' | '3d' | 'failed'} = {mode:'map'};

  render(props: StationView) {
    const active = this.state.mode === '3d';
    return h('div', {className:'station-display'},
      h('div', {className:'station-tools'},
        h('button', {type:'button', id:'station-flat', 'aria-pressed':!active, onClick:() => this.setState({mode:'map'})}, '平面图'),
        h('button', {type:'button', id:'station-3d', 'aria-pressed':active,
          onClick:() => this.setState({mode:typeof window.WebGL2RenderingContext === 'undefined' ? 'failed' : '3d'})}, '3D 预览')),
      this.state.mode === 'failed' && h('p', {role:'status'}, '3D 预览不可用，已显示平面图。请检查连接和 WebGL 2 支持后重试。'),
      active ? h(RackPreview, {...props, failed:() => this.setState({mode:'failed'})}) : h(MapView, props));
  }
}

function ModelHelp() {
  return h('details', {className:'station-help'},
    h('summary', null, '第一次打印，选哪个文件？'),
    h('p', null, '用 Bambu Studio 打开试配件的 3MF。切片就是把模型分成一层层，算出喷嘴每一层怎么走。先看切片预览，再打印。'),
    h('dl', null, [
      ['3MF', '打印用。这套机架已排好零件，需另选打印机、喷嘴和耗材。'],
      ['STL', '用三角形描述外形，适合单件补打，导入后核对尺寸和摆放方向。'],
      ['STEP / STP', '同一种工程模型，供建模软件量尺寸、改托盘和检查装配。'],
      ['GLB', '用于三维预览。本页用它展示机架和板卡，线束随间距调整。'],
      ['OBJ / MTL', 'OBJ 存外形，MTL 存材质。将两个文件放在一起，打开 OBJ。'],
    ].map(([name, explanation]) => h('div', {key:name}, h('dt', null, name), h('dd', null, explanation)))));
}

// Mount on demand, without changing onboarding selections or requesting any hardware action.
export class StationGuide extends Component<{}, {open: boolean}> {
  state = {open:false};
  render() {
    return h('div', {className:'station-guide'},
      h('button', {type:'button', id:'wiring-station-toggle', 'aria-expanded':this.state.open,
        onClick:() => this.setState({open:!this.state.open})}, '四层工位模拟与选线'),
      this.state.open && h(StationPlanner, {viewer:StationDisplay}),
      this.state.open && h(ModelHelp, {}));
  }
}
