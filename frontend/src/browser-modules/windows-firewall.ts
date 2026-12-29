const {h, Component} = window.preact;
const networks = {Domain:'域网络', Private:'专用网络', Public:'公用网络'};
const results = {
  Allowed:'有允许规则', Subnet:'仅本地子网', Missing:'未找到允许规则',
  Review:'规则受限或存在阻止规则', FirewallOff:'防火墙已关闭',
};
type Profile = keyof typeof networks;
type Result = keyof typeof results;
type Profiles = Partial<Record<Profile, Result>>;
export interface WindowsFirewall {port: number; profiles?: Profiles}

function checkedProfiles(value: Profiles | undefined) {
  if (!value || !Object.keys(value).length) return;
  if (Object.entries(value).every(([key, item]) => Object.prototype.hasOwnProperty.call(networks, key) &&
    typeof item === 'string' && Object.prototype.hasOwnProperty.call(results, item))) return value;
}

function guidance(profiles?: Profiles) {
  if (!profiles) return '未能读取防火墙规则，分享前请检查 Windows 入站设置。';
  const values = Object.values(profiles);
  if (profiles.Public && values.length === 1) return '当前是公用网络。请改用可信的工作网络或联系 IT。';
  if (values.includes('Review')) return '有入站规则需要核对，其他电脑可能无法访问。';
  if (new Set(values).size > 1) return '各网络的入站规则不同。请展开查看，核对分享所用的网络。';
  if (values.includes('Missing')) return '未找到匹配的入站允许规则，其他电脑可能无法访问。';
  if (values.includes('Subnet')) return '只允许同一子网访问。跨网段分享请联系 IT。';
  if (values.includes('FirewallOff')) return '检测到防火墙已关闭，请联系 IT 核对网络保护。';
  if (profiles.Public) return '公用网络也允许访问。请联系 IT 核对，只在可信的专用或域网络上分享。';
  return '本机规则允许访问。分享前请用另一台电脑打开工位首页验证。';
}

interface State {phase: 'checking' | 'done' | 'retired'; profiles?: Profiles}

// Mounted only for a real LAN listener in the owner's active view. The port
// is used to reject stale results and never sent as input to the diagnostic.
export class WindowsFirewallNotice extends Component<{port: number}, State> {
  state: State = {phase:'checking'};
  private pending?: AbortController;
  private checkAgain = false;

  componentDidMount() {
    window.addEventListener('focus', this.resume);
    window.addEventListener('online', this.resume);
    void this.check();
  }
  componentWillUnmount() {
    window.removeEventListener('focus', this.resume);
    window.removeEventListener('online', this.resume);
    this.checkAgain = false;
    this.pending?.abort();
    this.pending = undefined;
  }

  // Returning from Windows Settings can change the profile without changing
  // the listener. Coalesce changes during a read into one fresh check.
  private resume = () => {
    if (document.hidden || this.state.phase === 'retired') return;
    if (this.pending) this.checkAgain = true;
    else void this.check();
  };

  private async check() {
    if (this.pending) return;
    const controller = this.pending = new AbortController();
    const timer = window.setTimeout(() => controller.abort(), 11000);
    this.setState({phase:'checking', profiles:undefined});
    try {
      const response = await window.fetch('/api/access', {
        cache:'no-store', mode:'same-origin', signal:controller.signal, headers:{'X-DeckLab-Check':'windows-firewall'},
      });
      if (!response.ok && response.status !== 401 && response.status !== 403) throw new Error();
      const info: {windows_firewall?: WindowsFirewall} | null = response.ok ? await response.json() : null;
      if (controller.signal.aborted) throw new Error();
      const current = info?.windows_firewall;
      if (current?.port !== this.props.port) {
        this.checkAgain = false;
        this.setState({phase:'retired'});
      } else this.setState({phase:'done', profiles:checkedProfiles(current.profiles)});
    } catch {
      if (this.pending === controller) this.setState({phase:'done', profiles:undefined});
    } finally {
      window.clearTimeout(timer);
      this.pending = undefined;
      if (this.checkAgain) {
        this.checkAgain = false;
        this.resume();
      }
    }
  }

  render({port}: {port:number}, {phase, profiles}: State) {
    if (phase === 'retired') return null;
    const checking = phase === 'checking';
    const attention = !checking && (!profiles || !!profiles.Public || Object.values(profiles).some(v => v !== 'Allowed'));
    return h('aside', {className:'windows-firewall', 'data-attention':attention},
      h('div', {className:'firewall-head'}, h('strong', null, 'Windows 防火墙'), h('code', null, 'TCP ' + port),
        h('button', {type:'button', disabled:checking, onClick:() => { void this.check(); }}, '重新检查')),
      h('div', {role:'status'}, checking ? '正在检查工位的入站规则…' : guidance(profiles)),
      h('details', null, h('summary', null, '查看规则与设置方法'),
        profiles && h('ul', null, (Object.keys(networks) as Profile[]).map(name => {
          const value = profiles[name];
          return value && h('li', {key:name}, h('span', null, networks[name]), ' · ', h('span', null, results[value]));
        })),
        h('div', null, '在工位电脑打开「Windows 安全中心 → 防火墙和网络保护 → 允许应用通过防火墙」，选择「更改设置」，核对安装目录中的 decklab.exe。'),
        h('div', null, '只允许可信的域网络或专用网络。若由组织管理或找不到应用，请将上面的 TCP 端口告知 IT。'),
        h('div', null, '检查不会更改规则。请用另一台电脑测试工位首页，无需发送邀请链接或令牌。')));
  }
}

export function firewallNotice(port?: number) {
  return port && Number.isInteger(port) && port > 0 && port <= 65535 ? h(WindowsFirewallNotice, {key:port, port}) : null;
}
