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
    const setting = name === 'accept_dispatch' ? values.has(name) : name === 'lab_id'
      ? Number(value(values, name)) : value(values, name).trim();
    if (setting !== (connection[name] ?? (name === 'accept_dispatch' ? false : ''))) changes[name] = setting;
  }
  for (const name of ['password', 'api_token']) {
    const secret = value(values, name);
    if (secret) changes[name] = secret;
  }
  if (values.has('clear_mqtt')) {
    changes.username = '';
    changes.password = '';
  }
  return changes;
}
