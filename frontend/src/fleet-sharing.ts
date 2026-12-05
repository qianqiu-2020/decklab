// The workstation owns the enrollment secret. The form only collects the invite.
(function (global: Window) {
  'use strict';
  const {h, render, Component, Fragment, createRef} = global.preact;

  interface Station {
    enrolled: boolean;
    name: string;
    center_url: string;
    paused: boolean;
    share_all: boolean;
    shared_serials: string[];
    revision: number;
    last_sync: number;
    synced_revision?: number | null;
    error: string;
  }

  interface EnrollRequest {
    action: 'enroll';
    center_url: string;
    name: string;
    registration_code: string;
  }

  interface ConfigureRequest {
    action: 'configure';
    revision: number;
    paused: boolean;
    share_all: boolean;
    shared_serials: string[];
  }

  interface UnenrollRequest {
    action: 'unenroll';
    revision: number;
  }

  type StationRequest = EnrollRequest | ConfigureRequest | UnenrollRequest;
  const requestMessages = {
    enroll: ['正在注册工位…', '工位已注册'],
    configure: ['正在保存共享设置…', '共享设置已保存'],
    unenroll: ['正在退出中心…', '已退出中心'],
  };
  interface BoardInventory {
    devices: {serial?: string; identity_error?: string; info?: {identity_status?: string}; label?: string; key: string}[];
  }

  interface BoardChoices {
    devices: Map<string, string>;
    inventoryError: boolean;
  }

  async function stationRequest(payload: StationRequest | undefined, signal: AbortSignal): Promise<Station> {
    // The administrative API has a strict schema; terminal client IDs do not belong in it.
    const response = await global.fetch('/api/fleet-node', payload ? {
      method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(payload)
    } : {cache: 'no-store', signal});
    const result: Station = await response.json();
    if (!response.ok) {
      if (payload?.action === 'enroll' && response.status === 401) {
        throw new Error('注册码无效或已过期，请从中心获取新的注册码。');
      }
      throw new Error(result.error || '无法读取资源共享设置');
    }
    return result;
  }

  async function sharedBoards(station: Station, signal: AbortSignal): Promise<BoardChoices> {
    const devices = new Map<string, string>(station.shared_serials.map(serial => [serial, serial]));
    try {
      const response = await global.DeckLabUI.fetch('/api/devices', {cache: 'no-store', signal});
      if (!response.ok) throw new Error();
      const inventory: BoardInventory = await response.json();
      for (const board of inventory.devices) {
        if (!board.serial || board.identity_error || board.info?.identity_status !== 'confirmed') continue;
        const name = board.label || board.key;
        devices.set(board.serial, name && name !== board.serial ? name + ' · ' + board.serial : board.serial);
      }
      return {devices, inventoryError: false};
    } catch (error) {
      if (signal.aborted) throw error;
      return {devices, inventoryError: true};
    }
  }

  function Registration({station}: {station: Station}) {
    return h(Fragment, null,
      h('p', null, '注册后选择允许团队使用的设备。'),
      h('div', {class: 'settings-grid'},
        h('label', null, '中心地址', h('input', {name: 'center_url', type: 'url', required: true,
          defaultValue: station.center_url, placeholder: 'https://fleet.example.test'})),
        h('label', null, '工位名称', h('input', {name: 'station_name', type: 'text', required: true,
          defaultValue: station.name, maxLength: 80})),
        h('label', null, '一次性注册码', h('input', {name: 'registration_code', type: 'password',
          required: true, autoComplete: 'off'}))));
  }

  type ChangeChoice = (event: import('preact').TargetedEvent<HTMLInputElement>) => void;
  function Choice({label, checked, onChange, serial}: {
    label: string; checked: boolean; onChange: ChangeChoice; serial?: string;
  }) {
    return h('label', {class: 'fleet-resource-option'},
      h('input', {type: 'checkbox', checked, onChange, value: serial}),
      h('span', serial ? {'data-i18n-ignore': ''} : null, label));
  }

  interface Policy extends BoardChoices {
    paused: boolean;
    shareAll: boolean;
    selected: Set<string>;
  }

  interface PolicyProps extends Policy {
    station: Station;
    onPause: ChangeChoice;
    onAll: ChangeChoice;
    onBoard: (serial: string, checked: boolean) => void;
  }

  function awaitingSync(station: Station) {
    return station.enrolled && station.synced_revision !== undefined && station.synced_revision !== station.revision;
  }

  function SharingPolicy({station, devices, inventoryError, paused, shareAll, selected, onPause, onAll, onBoard}: PolicyProps) {
    const synced = station.last_sync ? new Date(station.last_sync * 1000) : null;
    const pending = awaitingSync(station);
    return h(Fragment, null,
      h('div', {class: 'fleet-station'},
        h('strong', {'data-i18n-ignore': ''}, station.name), h('span', {'data-i18n-ignore': ''}, station.center_url),
        h('p', null, h('span', null, pending ? '等待中心确认共享设置' : synced ? '最近同步' : '等待首次同步'),
          !pending && synced && h('time', {dateTime: synced.toISOString()}, synced.toLocaleString(document.documentElement.lang)))),
      h(Choice, {label: '暂停接收新申请', checked: paused, onChange: onPause}),
      h(Choice, {label: '共享全部设备（包含以后新增的设备）', checked: shareAll, onChange: onAll}),
      h('fieldset', {disabled: shareAll}, h('legend', null, '选择共享设备'),
        inventoryError && h('p', null, '暂时无法读取设备清单，已共享的设备仍保留。'),
        Array.from(devices, ([serial, label]) => h(Choice, {key: serial, serial, label,
          checked: shareAll || selected.has(serial), onChange: event => onBoard(serial, event.currentTarget.checked)})),
        !devices.size && h('p', null, '暂无可选择的设备')),
      station.error && h('p', {role: 'alert'}, station.error));
  }

  interface SharingState extends Policy {
    station: Station | null;
    busy: boolean;
    message: string;
    version: number;
  }

  class FleetSharing extends Component<import('preact').ClassAttributes<FleetSharing>, SharingState> {
    state: SharingState = {
      station: null, busy: true, message: '正在读取共享设置…', version: 0,
      devices: new Map(), inventoryError: false, paused: false, shareAll: false, selected: new Set(),
    };
    private form = createRef<HTMLFormElement>();
    private pending: AbortController | null = null;
    private syncRead: AbortController | null = null;
    private syncTimer: number | undefined;

    componentDidMount() { this.update(); }
    componentWillUnmount() {
      this.pending?.abort();
      this.stopSyncRead();
    }

    private stopSyncRead() {
      global.clearTimeout(this.syncTimer);
      this.syncRead?.abort();
      this.syncRead = null;
    }

    private watchSync(station: Station) {
      if (!awaitingSync(station)) return;
      const reader = this.syncRead = new AbortController();
      const deadline = Date.now() + 15000;
      const refresh = async () => {
        try {
          const updated = await stationRequest(undefined, reader.signal);
          if (reader.signal.aborted || updated.revision !== station.revision) return;
          // Update the receipt without replacing the form or the owner's draft.
          this.setState({station: updated});
          if (!awaitingSync(updated)) return;
        } catch (_) { /* The existing Refresh action can also recover a lost status read. */ }
        if (!reader.signal.aborted && Date.now() < deadline) this.syncTimer = global.setTimeout(refresh, 600);
      };
      this.syncTimer = global.setTimeout(refresh, 400);
    }

    payload(): EnrollRequest | ConfigureRequest | undefined {
      const {station, shareAll, paused, selected} = this.state;
      if (!station || !this.form.current) return;
      if (station.enrolled) {
        return {action: 'configure', revision: station.revision, paused, share_all: shareAll,
          shared_serials: Array.from(selected).sort()};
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
        station.shared_serials.some(serial => !this.state.selected.has(serial));
    }

    async update(payload?: StationRequest) {
      if (this.pending) return;
      this.stopSyncRead();
      const reading = new AbortController();
      this.pending = reading;
      const [starting, finished] = payload ? requestMessages[payload.action] : ['正在读取共享设置…', ''];
      this.setState({busy: true, message: starting});
      try {
        const station = await stationRequest(payload, reading.signal);
        if (reading.signal.aborted) return;
        const inventory = station.enrolled ? await sharedBoards(station, reading.signal) :
          {devices: new Map<string, string>(), inventoryError: false};
        if (reading.signal.aborted) return;
        this.setState(({version}) => ({station, ...inventory, version: version + 1,
          paused: station.paused, shareAll: station.share_all, selected: new Set(station.shared_serials),
          message: finished}));
        this.watchSync(station);
      } catch (error) {
        if (!reading.signal.aborted) this.setState({message: error instanceof Error ? error.message : String(error)});
      } finally {
        this.pending = null;
        if (!reading.signal.aborted) this.setState({busy: false});
      }
    }

    refresh() {
      if (!this.hasDraft() || global.confirm(global.DeckLabI18n.translate('有未保存的修改，确定放弃吗？'))) this.update();
    }

    unenroll(station: Station) {
      if (global.confirm(global.DeckLabI18n.translate('退出后需要新注册码才能重新接入。是否继续？'))) {
        this.update({action: 'unenroll', revision: station.revision});
      }
    }

    render(_: object, state: Readonly<SharingState>) {
      const {station, busy, message} = state;
      return h(Fragment, null,
        h('h3', null, '中心调度平台'),
        h('div', {class: 'settings-group'},
          station && h('form', {ref: this.form, key: state.version, inert: !!busy, onSubmit: (event: SubmitEvent) => {
            event.preventDefault();
            const payload = this.payload();
            if (payload) this.update(payload);
          }},
          station.enrolled ? h(SharingPolicy, {...state, station,
            onPause: event => this.setState({paused: event.currentTarget.checked}),
            onAll: event => this.setState({shareAll: event.currentTarget.checked}),
            onBoard: (serial, checked) => this.setState(({selected}) => {
              const next = new Set(selected);
              if (checked) next.add(serial); else next.delete(serial);
              return {selected: next};
            })}) : h(Registration, {station}),
          h('div', {class: 'settings-actions'},
            h('button', {class: 'pri', type: 'submit', disabled: busy}, station.enrolled ? '保存共享设置' : '注册工位'),
            h('button', {type: 'button', disabled: busy, onClick: () => this.refresh()}, '刷新状态'),
            station.enrolled && h('button', {type: 'button', disabled: busy,
              onClick: () => this.unenroll(station)}, '退出中心')))),
        h('p', {role: 'status'}, message),
        !station && !busy && h('button', {type: 'button', onClick: () => this.update()}, '刷新状态'));
    }
  }

  function create(pane: HTMLElement) {
    const page = createRef<FleetSharing>();
    return {
      open() { if (!page.current) render(h(FleetSharing, {ref: page}), pane); },
      hasDraft() { return !!page.current?.hasDraft(); },
      dispose() { if (page.current) render(null, pane); }
    };
  }

  Object.assign(global, {DeckLabFleetSharing: {create}});
})(window);
