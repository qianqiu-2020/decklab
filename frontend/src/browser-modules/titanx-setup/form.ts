import type {Candidate, Connection, InitialConfiguration} from './station';

function value(values: FormData, name: string): string {
  const selected = values.get(name);
  return typeof selected === 'string' ? selected : '';
}

export function initialConfiguration(data: FormData, boards: Candidate[],
                                     picks: ReadonlySet<string>): InitialConfiguration {
  const slots: Record<number, string> = {};
  boards.filter(board => picks.has(board.serial)).forEach((board, index) => {
    slots[index + 1] = board.serial;
  });
  const configuration: InitialConfiguration = {
    mode:'personal', slots, api_url:value(data, 'api_url').trim(), broker:value(data, 'broker').trim(),
    mcp_token:value(data, 'mcp_token').trim(), agent_key:value(data, 'agent_key').trim(),
    allow_plain_mqtt:data.has('allow_plain_mqtt'),
  };
  if (value(data, 'username')) configuration.username = value(data, 'username').trim();
  if (value(data, 'password')) configuration.password = value(data, 'password');
  return configuration;
}

export function connectionChanges(values: FormData, connection: Connection) {
  const changes: Record<string, string | boolean> = {};
  for (const name of ['broker', 'username'] as const) {
    const setting = value(values, name).trim();
    if (setting !== (connection[name] ?? '')) changes[name] = setting;
  }
  if (!!connection.allow_plain_mqtt !== values.has('allow_plain_mqtt')) {
    changes.allow_plain_mqtt = values.has('allow_plain_mqtt');
  }
  for (const name of ['password', 'mcp_token', 'agent_key']) {
    const secret = name === 'password' ? value(values, name) : value(values, name).trim();
    if (secret) changes[name] = secret;
  }
  if (values.has('clear_mqtt')) {
    changes.username = '';
    changes.password = '';
  }
  return changes;
}
