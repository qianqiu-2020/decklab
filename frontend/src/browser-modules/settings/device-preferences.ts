import type {PreferencesSnapshot} from './client';
import type {JSONObject} from './transfer';
import type {TargetedEvent} from 'preact';

const {Component, h} = window.preact;
type Props = {snapshot: PreferencesSnapshot; configuration: JSONObject; onChange: (value: JSONObject) => void};
const text = (value: unknown) => typeof value === 'string' ? value : '';

export class DevicePreferencesEditor extends Component<Props, {filter: string}> {
  state = {filter:''};

  render({snapshot, configuration, onChange}: Props, {filter}: {filter: string}) {
    const boards = (configuration.boards || {}) as Record<string, JSONObject>;
    const ports = (configuration.ports || {}) as Record<string, JSONObject>;
    const savedBoards = (snapshot.configuration.boards || {}) as Record<string, JSONObject>;
    const connections = snapshot.connections || {};
    const query = filter.trim().toLowerCase();
    const visible = (...values: string[]) => values.join(' ').toLowerCase().includes(query);
    const update = (group: 'boards' | 'ports', key: string, entry: JSONObject) =>
      onChange({...configuration, [group]:{...(group === 'boards' ? boards : ports), [key]:entry}});
    const knownBoards = Object.keys({...savedBoards, ...boards}).sort();
    const knownPorts = [...new Set([...Object.keys(ports), ...Object.keys(connections)])].sort();
    const boardRows = knownBoards.filter(serial => visible(serial, text(boards[serial]?.label || savedBoards[serial]?.label)));
    const portRows = knownPorts.filter(port => visible(port, text(ports[port]?.label), connections[port]?.serial || ''));
    return h('div', {className:'settings-preference-editor'},
      h('label', null, '筛选设备或串口', h('input', {type:'search', value:filter,
        onInput:event => this.setState({filter:event.currentTarget.value})})),
      h('div', {className:'settings-preference-list'},
        h('h4', null, '板卡名称'),
        boardRows.map(serial => {
          const entry = boards[serial] ?? savedBoards[serial] ?? {};
          return h('div', {key:serial, className:'settings-preference-row'},
            h('code', {'data-i18n-ignore':''}, serial),
            h('label', null, '设备名称', h('input', {'data-board-label':serial, value:text(entry.label), maxLength:120,
              onInput:event => update('boards', serial, {...entry, label:event.currentTarget.value})})));
        }),
        !boardRows.length && h('p', null, query ? '没有匹配的板卡' : '还没有登记板卡')),
      h('details', {className:'settings-group'},
        h('summary', null, '串口探测与临时名称'),
        h('p', null, '串口名称用于尚未识别的连接。探测覆盖按串口位置保存。'),
        portRows.map(port => {
          const entry = ports[port] ?? {};
          const probe = (entry.probe || {}) as JSONObject;
          const mode = text(probe.mode);
          return h('div', {key:port, className:'settings-preference-row settings-preference-port'},
            h('code', {'data-i18n-ignore':''}, port),
            h('label', null, '串口临时名称', h('input', {'data-port-label':port, value:text(entry.label), maxLength:120,
              onInput:event => update('ports', port, {...entry, label:event.currentTarget.value || null})})),
            h('label', null, '探测模式', h('select', {'data-port-probe':port, value:mode,
              onChange:(event: TargetedEvent<HTMLSelectElement>) => {
                const next = event.currentTarget.value;
                update('ports', port, {...entry, probe:next ? {mode:next, command:next === 'custom' ? text(probe.command) : ''} : null});
              }}, h('option', {value:''}, '沿用工位默认值'), h('option', {value:'linux'}, '内置 Linux 探测'),
              h('option', {value:'manual'}, '仅终端'), h('option', {value:'custom'}, '自定义命令'))),
            mode === 'custom' ? h('label', {className:'settings-wide'}, '自定义探测命令',
              h('textarea', {'data-port-command':port, rows:3, value:text(probe.command),
                onInput:(event: TargetedEvent<HTMLTextAreaElement>) => update('ports', port, {...entry, probe:{mode, command:event.currentTarget.value}})})) : null);
        }), !portRows.length && h('p', null, query ? '没有匹配的串口' : '还没有串口配置')));
  }
}
