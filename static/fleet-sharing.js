// The workstation owns the enrollment secret. Only this local form sends it.
(function (global) {
  'use strict';
  const {h, render, Component, Fragment, createRef} = global.preact;

  async function stationRequest(payload, signal) {
    // The administrative API has a strict schema; terminal client IDs do not belong in it.
    const response = await global.fetch('/api/fleet-node', payload ? {
      method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(payload)
    } : {cache: 'no-store', signal});
    const result = await response.json();
    if (!response.ok) {
      if (payload?.action === 'enroll' && response.status === 401) {
        throw new Error('注册码无效或已过期，请从中心获取新的注册码。');
      }
      throw new Error(result.error || '无法读取资源共享设置');
    }
    return result;
  }

  async function sharedBoards(station, signal) {
    const devices = new Map(station.shared_serials.map(serial => [serial, serial]));
    try {
      const response = await global.DeckLabUI.fetch('/api/devices', {cache: 'no-store', signal});
      if (!response.ok) throw new Error();
      const inventory = await response.json();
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

  function Registration({station}) {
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

  function Choice({label, checked, onChange, serial}) {
    return h('label', {class: 'fleet-resource-option'},
      h('input', {type: 'checkbox', checked, onChange, value: serial}),
      h('span', serial ? {'data-i18n-ignore': ''} : null, label));
  }

  function SharingPolicy({station, devices, inventoryError, paused, shareAll, selected, onPause, onAll, onBoard}) {
    const synced = station.last_sync ? new Date(station.last_sync * 1000) : null;
    return h(Fragment, null,
      h('div', {class: 'fleet-station'},
        h('strong', {'data-i18n-ignore': ''}, station.name), h('span', {'data-i18n-ignore': ''}, station.center_url),
        h('p', null, h('span', null, synced ? '最近同步' : '等待首次同步'),
          synced && h('time', {dateTime: synced.toISOString()}, synced.toLocaleString(document.documentElement.lang)))),
      h(Choice, {label: '暂停接收新申请', checked: paused, onChange: onPause}),
      h(Choice, {label: '共享全部设备（包含以后新增的设备）', checked: shareAll, onChange: onAll}),
      h('fieldset', {disabled: shareAll}, h('legend', null, '选择共享设备'),
        inventoryError && h('p', null, '暂时无法读取设备清单，已共享的设备仍保留。'),
        Array.from(devices, ([serial, label]) => h(Choice, {key: serial, serial, label,
          checked: shareAll || selected.has(serial), onChange: event => onBoard(serial, event.currentTarget.checked)})),
        !devices.size && h('p', null, '暂无可选择的设备')),
      station.error && h('p', {role: 'alert'}, station.error));
  }

  class FleetSharing extends Component {
    constructor(props) {
      super(props);
      this.state = {station: null, busy: true, message: '正在读取共享设置…', version: 0};
      this.form = createRef();
      this.pending = null;
    }

    componentDidMount() { this.update(); }
    componentWillUnmount() { this.pending?.abort(); }

    payload() {
      const {station, shareAll, paused, selected} = this.state;
      if (station.enrolled) {
        return {action: 'configure', revision: station.revision, paused, share_all: shareAll,
          shared_serials: Array.from(selected).sort()};
      }
      const inputs = this.form.current.elements;
      return {action: 'enroll', center_url: inputs.center_url.value.trim(), name: inputs.station_name.value.trim(),
        registration_code: inputs.registration_code.value.trim()};
    }

    hasDraft() {
      const {station} = this.state;
      if (!station || !this.form.current) return false;
      const data = this.payload();
      if (!station.enrolled) {
        return data.center_url !== (station.center_url || '').trim() || data.name !== (station.name || '').trim()
          || !!data.registration_code;
      }
      return data.paused !== station.paused || data.share_all !== station.share_all ||
        data.shared_serials.length !== station.shared_serials.length ||
        station.shared_serials.some(serial => !this.state.selected.has(serial));
    }

    async update(payload) {
      if (this.pending) return;
      const reading = new AbortController();
      this.pending = reading;
      const enroll = payload?.action === 'enroll';
      this.setState({busy: true, message: payload ? (enroll ? '正在注册工位…' : '正在保存共享设置…') : '正在读取共享设置…'});
      try {
        const station = await stationRequest(payload, reading.signal);
        if (reading.signal.aborted) return;
        const inventory = station.enrolled ? await sharedBoards(station, reading.signal) : {};
        if (reading.signal.aborted) return;
        this.setState(({version}) => ({station, ...inventory, version: version + 1,
          paused: station.paused, shareAll: station.share_all, selected: new Set(station.shared_serials),
          message: payload ? (enroll ? '工位已注册' : '共享设置已保存') : ''}));
      } catch (error) {
        if (!reading.signal.aborted) this.setState({message: error.message});
      } finally {
        this.pending = null;
        if (!reading.signal.aborted) this.setState({busy: false});
      }
    }

    refresh() {
      if (!this.hasDraft() || global.confirm(global.DeckLabI18n.translate('有未保存的修改，确定放弃吗？'))) this.update();
    }

    render(_, state) {
      const {station, busy, message} = state;
      return h(Fragment, null,
        h('h3', null, '中心调度平台'),
        h('div', {class: 'settings-group'},
          station && h('form', {ref: this.form, key: state.version, inert: !!busy, onSubmit: event => {
            event.preventDefault();
            this.update(this.payload());
          }},
          station.enrolled ? h(SharingPolicy, {...state,
            onPause: event => this.setState({paused: event.currentTarget.checked}),
            onAll: event => this.setState({shareAll: event.currentTarget.checked}),
            onBoard: (serial, checked) => this.setState(({selected}) => {
              const next = new Set(selected);
              if (checked) next.add(serial); else next.delete(serial);
              return {selected: next};
            })}) : h(Registration, {station}),
          h('div', {class: 'settings-actions'},
            h('button', {class: 'pri', type: 'submit', disabled: busy}, station.enrolled ? '保存共享设置' : '注册工位'),
            h('button', {type: 'button', disabled: busy, onClick: () => this.refresh()}, '刷新状态')))),
        h('p', {role: 'status'}, message),
        !station && !busy && h('button', {type: 'button', onClick: () => this.update()}, '刷新状态'));
    }
  }

  function create(pane) {
    const page = createRef();
    return {
      open() { if (!page.current) render(h(FleetSharing, {ref: page}), pane); },
      hasDraft() { return !!page.current?.hasDraft(); },
      dispose() { if (page.current) render(null, pane); }
    };
  }

  global.DeckLabFleetSharing = {create};
})(window);
