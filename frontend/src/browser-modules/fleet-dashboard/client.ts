const api = '/api/fleet';

export class ProjectCredentialError extends Error {}
export class FleetHttpError extends Error {
  constructor(message: string, readonly status: number) { super(message); }
}

export function errorText(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

export type ProjectCredential = {bearer: string} | {session: string};

export async function request<T>(credential: ProjectCredential | null, path: string, body?: object, signal?: AbortSignal): Promise<T> {
  const headers = new Headers();
  const bearer = credential && 'bearer' in credential;
  if (credential) {
    if ('bearer' in credential) headers.set('Authorization', 'Bearer ' + credential.bearer);
    else headers.set('X-DeckLab-Center-Session', credential.session);
  }
  if (body) headers.set('Content-Type', 'application/json');
  const response = await window.fetch(api + path, {method: body ? 'POST' : 'GET', headers, signal,
    body: body ? JSON.stringify(body) : undefined, cache: 'no-store',
    credentials: bearer && path !== '/browser-session' ? 'omit' : 'same-origin',
    referrerPolicy: 'no-referrer', redirect: 'error'});
  const data = await response.json().catch(error => {
    if (response.ok) throw error;
    return {};
  }) as T & {error?: string; code?: string};
  if (!response.ok) {
    const reason = data.error || data.code || String(response.status);
    if (response.status === 401) throw new ProjectCredentialError(reason);
    throw new FleetHttpError(reason, response.status);
  }
  return data;
}

export function randomId() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('');
}

export function selectionPath(id: string) { return '/allocations/' + encodeURIComponent(id); }
