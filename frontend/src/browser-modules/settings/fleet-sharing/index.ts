import type {ClassAttributes} from 'preact';
import {maintenanceSupported, sharedBoards, stationRequest, type BoardChoices, type ConfigureRequest, type EnrollRequest,
  type Station, type StationRequest} from './client';
import {awaitingSync, Registration, SharingPolicy, type Policy} from './view';

const {h, Component, Fragment, createRef} = window.preact;
const normalInterval = 4000;
const syncInterval = 600;
const syncWindow = 15000;
const requestMessages = {
  enroll: ['正在注册工位…', '工位已注册'],
  configure: ['正在保存共享设置…', '共享设置已保存'],
  unenroll: ['正在退出中心…', '已退出中心'],
};

interface SharingState extends Policy {
  station: Station | null;
  busy: boolean;
  stale: boolean;
  message: string;
  version: number;
}
interface SharingProps extends ClassAttributes<FleetSharing> {active: boolean; refreshAccess?: () => void}

function inventory(station: Station, signal: AbortSignal): BoardChoices | Promise<BoardChoices> {
  return station.enrolled ? sharedBoards(station, signal) : {devices: new Map(), inventoryError: false};
}

export class FleetSharing extends Component<SharingProps, SharingState> {
  state: SharingState = {
    station: null, busy: true, stale: false, message: '正在读取共享设置…', version: 0,
    devices: new Map(), inventoryError: false, paused: false, shareAll: false, selected: new Set(), maintenance: new Set(),
  };
  private form = createRef<HTMLFormElement>();
  private pending: AbortController | null = null;
  private monitor: AbortController | null = null;
  private timer: number | undefined;

  componentDidMount() {
    document.addEventListener('visibilitychange', this.visibilityChanged);
    void this.update();
  }

  componentDidUpdate(previous: Readonly<SharingProps>) {
    if (previous.active !== this.props.active) this.visibilityChanged();
  }

  componentWillUnmount() {
    document.removeEventListener('visibilitychange', this.visibilityChanged);
    this.pending?.abort();
    this.stopMonitor();
  }

  private visibilityChanged = () => {
    if (!this.props.active || document.hidden) this.stopMonitor();
    else this.startMonitor();
  };

  private stopMonitor() {
    window.clearTimeout(this.timer);
    this.monitor?.abort();
    this.monitor = null;
  }

  private startMonitor() {
    if (this.monitor || this.pending || !this.state.station || this.state.station.station_origin_retired || !this.props.active || document.hidden) return;
    const reader = this.monitor = new AbortController();
    const deadline = Date.now() + syncWindow;
    const refresh = async () => {
      let quickPoll = false;
      try {
        const updated = await stationRequest(undefined, reader.signal);
        if (reader.signal.aborted) return;
        const previous = this.state.station;
        quickPoll = awaitingSync(updated);
        if (!previous || updated.revision !== previous.revision) {
          if (this.hasDraft()) this.setState({stale: true});
          else {
            const choices = await inventory(updated, reader.signal);
            if (reader.signal.aborted) return;
            // The owner may start editing while the new inventory is loading.
            if (this.hasDraft()) this.setState({stale: true});
            else this.applyStation(updated, choices, '');
          }
        } else if (updated.last_sync !== previous.last_sync || updated.synced_revision !== previous.synced_revision
            || updated.error !== previous.error) {
          this.setState({station: updated});
        }
      } catch (_) { /* Retry the passive read while this tab is visible. */ }
      if (!reader.signal.aborted) {
        this.timer = window.setTimeout(refresh, quickPoll && Date.now() < deadline ? syncInterval : normalInterval);
      }
    };
    this.timer = window.setTimeout(refresh, 400);
  }

  private applyStation(station: Station, choices: BoardChoices, message: string) {
    this.setState(({version}) => ({station, ...choices, version: version + 1, stale: false,
      paused: station.paused, shareAll: station.share_all, selected: new Set(station.shared_serials), maintenance: new Set(station.maintenance_serials || []), message}));
  }

  private payload(): EnrollRequest | ConfigureRequest | undefined {
    const {station, shareAll, paused, selected, maintenance} = this.state;
    if (!station || !this.form.current) return;
    if (station.enrolled) {
      return {action: 'configure', revision: station.revision, paused, share_all: shareAll,
        shared_serials: Array.from(selected).sort(),
        ...(station.maintenance_serials ? {maintenance_serials: [...maintenance].filter(serial => shareAll || selected.has(serial)).sort()} : {})};
    }
    const inputs = this.form.current.elements;
    const inputValue = (name: 'center_url' | 'station_name' | 'registration_code') =>
      (inputs.namedItem(name) as HTMLInputElement).value.trim();
    return {action: 'enroll', center_url: inputValue('center_url'), name: inputValue('station_name'),
      registration_code: inputValue('registration_code')};
  }

  hasDraft() {
    const {station} = this.state;
    const data = this.payload();
    if (!station || !data) return false;
    if (data.action === 'enroll') {
      return data.center_url !== (station.center_url || '').trim() || data.name !== (station.name || '').trim()
        || !!data.registration_code;
    }
    return data.paused !== station.paused || data.share_all !== station.share_all ||
      data.shared_serials.length !== station.shared_serials.length ||
      station.shared_serials.some(serial => !this.state.selected.has(serial)) ||
      (data.maintenance_serials ?? []).join('\0') !== (station.maintenance_serials ?? []).join('\0');
  }

  private async update(payload?: StationRequest) {
    if (this.pending || (payload && this.state.stale)) return;
    this.stopMonitor();
    const reading = this.pending = new AbortController();
    const [starting, finished] = payload ? requestMessages[payload.action] : ['正在读取共享设置…', ''];
    this.setState({busy: true, message: starting});
    try {
      const station = await stationRequest(payload, reading.signal);
      if (reading.signal.aborted) return;
      if (payload?.action === 'enroll' || payload?.action === 'unenroll') this.props.refreshAccess?.();
      const choices = await inventory(station, reading.signal);
      if (!reading.signal.aborted) this.applyStation(station, choices, finished);
    } catch (error) {
      if (!reading.signal.aborted) this.setState({message: error instanceof Error ? error.message : String(error)});
    } finally {
      this.pending = null;
      if (!reading.signal.aborted) this.setState({busy: false}, () => this.startMonitor());
    }
  }

  private refresh() {
    if (!this.hasDraft() || window.confirm(window.DeckLabI18n.translate('有未保存的修改，确定放弃吗？'))) void this.update();
  }

  private unenroll(station: Station) {
    const prompt = station.self_enrolled ? '退出将移除工位登记并停用原域名。是否继续？' : '退出后需要新注册码才能重新接入。是否继续？';
    if (window.confirm(window.DeckLabI18n.translate(prompt))) {
      void this.update({action: 'unenroll', revision: station.revision});
    }
  }

  render(_: Readonly<SharingProps>, state: Readonly<SharingState>) {
    const {station, busy, stale, message} = state;
    if (station?.station_origin_retired) return h('p', {role:'status'}, '已退出中心，原域名已停用。请在工位本机重新打开。');
    return h(Fragment, null,
      h('h3', null, '中心调度平台'),
      h('div', {class: 'settings-group'},
        station && h('form', {ref: this.form, key: state.version, inert: busy, onSubmit: (event: SubmitEvent) => {
          event.preventDefault();
          const payload = this.payload();
          if (payload) void this.update(payload);
        }},
        station.enrolled ? h(SharingPolicy, {...state, station,
          onPause: event => this.setState({paused: event.currentTarget.checked}),
          onAll: event => {
            const shareAll = event.currentTarget.checked;
            this.setState(({station, devices, selected, maintenance}) => {
              const next = new Set(maintenance);
              if (shareAll && station && !station.share_all && maintenanceSupported(station)) {
                for (const serial of devices.keys()) {
                  if (!selected.has(serial)) next.add(serial);
                }
              }
              return {shareAll, maintenance: next};
            });
          },
          onBoard: (serial, checked) => this.setState(({selected, maintenance}) => {
            const boards = new Set(selected), maintained = new Set(maintenance);
            if (checked) {
              boards.add(serial);
              if (maintenanceSupported(station)) maintained.add(serial);
            } else {
              boards.delete(serial);
              maintained.delete(serial);
            }
            return {selected: boards, maintenance: maintained};
          }),
          onMaintenance: (serial, checked) => this.setState(({maintenance}) => {
            const next = new Set(maintenance);
            if (checked) next.add(serial); else next.delete(serial);
            return {maintenance:next};
          })}) : h(Registration, {station}),
        stale && h('p', {role: 'alert'}, '其他客户端已更新共享设置。刷新状态后再保存。'),
        h('div', {class: 'settings-actions'},
          h('button', {class: 'pri', type: 'submit', disabled: busy || stale}, station.enrolled ? '保存共享设置' : '注册工位'),
          h('button', {type: 'button', disabled: busy, onClick: () => this.refresh()}, '刷新状态'),
          station.enrolled && h('button', {type: 'button', disabled: busy || stale,
            onClick: () => this.unenroll(station)}, '退出中心')))),
      h('p', {role: 'status'}, message),
      !station && !busy && h('button', {type: 'button', onClick: () => void this.update()}, '刷新状态'));
  }
}
