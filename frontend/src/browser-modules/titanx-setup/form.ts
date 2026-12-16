import type {Candidate, Connection, InitialConfiguration} from './station';

export function value(values: FormData, name: string): string {
  const selected = values.get(name);
  return typeof selected === 'string' ? selected : '';
}

export function validCom(first: number, count: number) {
  return Number.isInteger(first) && first >= 1 && first + count - 1 <= 65535;
}

export function initialConfiguration(data: FormData, boards: Candidate[], picks: ReadonlySet<string>,
                                     firstCom: number, lab: number): InitialConfiguration {
  const slots: Record<number, string> = {}, projects: Record<number, string> = {};
  boards.filter(board => picks.has(board.serial)).forEach((board, index) => {
    slots[index + 1] = board.serial;
    const project = value(data, 'project:' + board.serial).trim();
    if (project) projects[index + 1] = project;
  });
  if (data.has('mcp_token')) {
    const configuration: InitialConfiguration = {
      mode:'personal', slots, api_url:value(data, 'api_url').trim(), broker:value(data, 'broker').trim(),
      mcp_token:value(data, 'mcp_token').trim(), agent_key:value(data, 'agent_key').trim(),
      allow_plain_mqtt:data.has('allow_plain_mqtt'),
    };
    if (value(data, 'username')) configuration.username = value(data, 'username').trim();
    if (value(data, 'password')) configuration.password = value(data, 'password');
    return configuration;
  }
  const configuration: InitialConfiguration = {
    slots, projects, first_com:firstCom, lab_id:lab, accept_dispatch:data.has('accept_dispatch'),
  };
  for (const name of ['api_url', 'api_token', 'node_id', 'broker', 'username', 'password', 'project'] as const) {
    const raw = value(data, name);
    const setting = name === 'api_token' || name === 'password' ? raw : raw.trim();
    if (setting) configuration[name] = setting;
  }
  return configuration;
}

export function connectionChanges(values: FormData, connection: Connection) {
  const changes: Record<string, string | number | boolean> = {};
  for (const name of ['broker', 'api_url', 'lab_id', 'username', 'project', 'accept_dispatch'] as const) {
    if (connection.mode === 'personal' && name !== 'broker' && name !== 'username') continue;
    const setting = name === 'accept_dispatch' ? values.has(name) : name === 'lab_id'
      ? Number(value(values, name)) : value(values, name).trim();
    if (setting !== (connection[name] ?? (name === 'accept_dispatch' ? false : ''))) changes[name] = setting;
  }
  const personal = connection.mode === 'personal';
  if (personal && !!connection.allow_plain_mqtt !== values.has('allow_plain_mqtt')) {
    changes.allow_plain_mqtt = values.has('allow_plain_mqtt');
  }
  for (const name of personal ? ['password', 'mcp_token', 'agent_key'] : ['password', 'api_token']) {
    const secret = name === 'password' ? value(values, name) : value(values, name).trim();
    if (secret) changes[name] = secret;
  }
  if (values.has('clear_mqtt')) {
    changes.username = '';
    changes.password = '';
  }
  return changes;
}
